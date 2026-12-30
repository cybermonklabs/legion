# Codex old-release upgrade with one torn sent history

Prepared fixtures only. No build, typecheck, test, host, container, control generation, or runtime qualification was run for these files.

## Selection and composition

The repaired final D is not named yet. The source was first read at `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, which is superseded for Codex. The old release is `a42a01bc43a6fd2a63a8c226335e6c8e3605a841`. Both new selections require that exact `--base`:

| Host | Placement/store | Case/schedule | Release order |
| --- | --- | --- | --- |
| Codex | local / ordinary file state | `upgrade/torn-sent-upgrade` | base → D |
| Codex | local / ordinary file state | `upgrade/torn-sent-return-and-back` | base → D → base → D |

No new environment variable is required. `HOST_RECORDS_CODE_MODE=1` remains the existing driver's optional code-mode selection; these two schedules do not claim the separate hook code-mode matrix. `HOST_RECORDS_CODEX_LAYOUT_FILE` is refused: replacement-container proof is a different selection. Use the driver's existing pinned Codex CLI and stack, including real NATS, listener, Dispatch, broker, tmux, and the scripted model. These fixtures do not add a product proof hook.

The owner of the composed scratch driver must copy `host-records-codex-torn-sent-upgrade.ts` beside its existing helpers, then register it once:

```sh
python3 /legion/scratch/tmp/tester/later/codex-torn-sent-wire.py wire /PATH/TO/COMPOSED/scripts/e2e/lib
```

The wire checks all registration anchors before writing either table. It changes only that composed driver's Codex schedule table and switch. It starts nothing. It does not change the shared frozen driver or any product file.

The parent's future off-pod command shape is:

```sh
bash scripts/e2e/host-records-relay.sh --host codex --case upgrade \
  --schedule torn-sent-upgrade \
  --base a42a01bc43a6fd2a63a8c226335e6c8e3605a841 \
  --evidence-dir /NEW/BASE-D/EVIDENCE

bash scripts/e2e/host-records-relay.sh --host codex --case upgrade \
  --schedule torn-sent-return-and-back \
  --base a42a01bc43a6fd2a63a8c226335e6c8e3605a841 \
  --evidence-dir /NEW/BASE-D-BASE-D/EVIDENCE
```

Run these from a product-plus-qualified-driver checkout, not bare D. Bind the product, driver, packed plugin digests and pinned CLI digest in the parent's run record. The existing `sched.sh` matrix fields can represent them as `host=codex`, the base above, empty version/environment, and the two `upgrade/...` selectors. No matrix was edited here.

## What actually creates the old files

Each pre-D visit runs the packed old release. After its turn is idle, the fixture sends two genuine Dispatch messages and waits for each to show and settle. `QueueWatch` must observe exactly one real `codex queue --message=...` child for each. The child's exact message determines the SHA-256 filename. The fixture refuses a hook-only delivery, a missing queue run, a missing `sent` array, a missing Dispatch message ID, a new-writer identity/run ID, a missing old handled attempt/take marker, or a rollout without the native `UserMessage` companion.

Only then does `CodexHost.kill()` end every owned host process. The fixture additionally checks the captured plugin PIDs and start times are gone. After that stop, it removes the final byte of the real target's `sent/<digest>.json`. The result must fail JSON parsing. It does not create a made-up digest path, seed queue history, write a rollout, invent a take marker, or manufacture a completion.

The valid sibling's bytes are preserved. Replay and turns files are captured before corruption and checked unchanged at injection and throughout the D visit. Both old target and sibling files must retain their exact expected bytes. In the return selection, the first corrupt target remains beside its first valid sibling. The second old visit produces another real pair; only that new target's final byte is removed before the second D start. The actual `readdirSync` order of the sent directory is recorded, not controlled or claimed as a full read-order matrix.

The target's original bytes are evidence only. Nothing restores them before D, and the fixture does not use them to reconstruct the damaged message. The valid sibling is the message whose imported queue history and no-repeat behavior are required. The damaged target is also re-offered after D starts (its handled attempt and `.taken` marker survive truncation), and must settle while staying at 1 shown row rather than duplicating or hanging.

## Behavioral requirements at each D start

1. The sibling produces an actual `person-row` in D's journal with its real Dispatch ID, exact `legacy:<digest>:<index>` run ID, content digest, and queue timestamp. At the second D start the first sibling's imported run must remain too.
2. Each valid sibling and each damaged target still has exactly one shown row and settles after the existing new-sequence replay and direct-delivery helpers run. Messages handled by the shared return helper are replayed through those same helpers.
3. A post on an independently followed topic and a post to the held role, both published while no host runs, each show once after D starts. Their absence is checked before the start. The role still belongs to the session.
4. Fresh session, person, independent-topic and role mail each show once and settle on D. Fresh direct/person mail also requires D's completion record.
5. The old role message remains shown once. The ordinary return helper additionally changes follows on rollback, handles fresh base mail, preserves handled rows at the second D start, shows the newly owed topic post and hides the post on the topic that base unfollowed.
6. The exact torn path is logged once within each D host generation. A later D process may log the still-corrupt path once again: `unreadSentFiles` is process-local, not a permanent warning ledger.

Warnings are read from the pinned Codex host's own `logs_<N>.sqlite`, not from a synthetic sink or a direct call of `sentRuns`. The query uses the persisted `feedback_log_body` field. Codex 0.171.0's [stdio launcher](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/rmcp-client/src/stdio_server_launcher.rs#L583-L606) logs each MCP stderr line, and its [logs runtime](https://github.com/openai/codex/blob/rust-v0.171.0/codex-rs/state/src/runtime/logs.rs) persists that field. The fixture records log database path, row ID and process UUID. A warning absent from the real log is a failure/prerequisite problem, never inferred as present.

## Evidence and negative control

Each host directory contains `torn-sent-upgrade.jsonl` with these stages:

- `old-release-stopped-and-torn`: release order; generation; actual terminated process identities; session/thread; exact target path and message-body digest; target before/after size, SHA-256 and base64 bytes; real queue argv; old run fields/index; input rows and sibling native companion; byte-exact valid sibling/replay/turn/take-marker evidence; pending publication and role text; observed sent-directory order.
- `head-migrated`: the valid imported run, actual warning log rows, pending topic/role conversation rows, sibling and target rows, role and follows.
- `head-failed`: the error class, current-generation resume row, live plugin processes, warning, missing imports and pending rows, plus `isolationCausePresent`.
- `complete`: observed release order, head visit count, final warning rows, follows and held role.

The inherited capture, `served-by.jsonl`, queue observer, termination log, relay log and scripted model log remain the host/transport evidence. They must agree with the fixture's evidence; a fixture JSON row alone is no runtime pass.

The control generator is intentionally narrow:

```sh
python3 /legion/scratch/tmp/tester/later/codex-torn-sent-wire.py control \
  --repo /PATH/TO/REPOSITORY \
  --product "$FINAL_D_SHA" \
  --out /NEW/TORN-SENT-CONTROL
```

It reads that immutable product and writes a patch plus manifest in the caller's new output directory. It does not apply the patch, build, commit or start a host. The patch changes only the `sentRuns` per-file catch in `packages/claude-envoy/src/codex/codex-inbox.ts`: `continue` becomes `throw error`. It preserves the once-per-file warning. This restores the malformed-file propagation that the broad `R/parts/controls/D/queue.patch` hunk exposes, without reverting hook lifetime, queue ordering, run identities, batch returns, or any other queue behavior. Product/source/fixture/patch SHA-256 values and selectors are emitted into the manifest.

Expected control red after genuine old setup:

> A torn sent file prevented valid old history and pending mail from migrating

That red is emitted only for a `DeadlineError` with a live plugin and native resume prompt, one actual warning naming the precise target path, no valid sibling import, no pending topic or role row, and unchanged corrupt/sibling/replay/turn bytes. The proposed mechanism is source-grounded: `earlierRuns` awaits all `sentRuns` reads before takeover imports or registration can complete, so throwing for one damaged file blocks the valid sibling and waiting mail. This is an expected result, not an observed control failure. A timeout without those cause rows, a build/setup refusal, or a different assertion earns no control credit.

Use the same fixture bytes and base on positive and separately recorded control products. The manifest's `product` must equal the positive run's final D. Parent qualification must record the applied patch, control product tree and composed driver identity. Do not apply this fault to the positive product, and do not treat the broad queue mutation as the same control.

## Exact reuse and bounded coverage

- `host-records-return.ts:returnAndBack` supplies the base → D → base → D state machine, rollback follow replacement, old/new mail, handled-copy suppression and owed/not-owed topic checks. Its existing `boundary` callback runs only the first base → D half for `torn-sent-upgrade`; no second copy of the return suite was added.
- `host-records-role.ts:claimedRole` supplies real role claim, publication and holder checks.
- `CodexScenarios.send/shown/repeated/handed/committed`, `CodexHost.start/installPlugin/resume/kill/capture/interests/follow`, `QueueWatch`, `inspect`, and `companionRows` supply the existing host and delivery observations.
- `legacyTakeover` was read as the existing stop-old / inspect-old-files / install-head pattern. It is not called: it seeds attempt-only and command states, which this fault-isolation proof must not seed.

The current spec's R2 says the first start takes over today's handled mail/follows and that a start after a return to that release does the same (`spec44.txt:102`). Verification `c-lost-record` names the return with changed follows and a freshly handled old-release message (`v42.txt:27-28`). The architect explicitly requires the old Codex upgrade orders with a torn `sent/<digest>.json` ([acceptance comment](dispatch://INFRA-8612/comment/4bd08cbe-e0b4-456d-9396-f44ec43ef97c)).

`R/parts/work/dfix/tests/codex-record-takeover.test.ts` does not enumerate all permutations of replay/attempt/take/sent file writes. Its named orders include an initial upgrade and a later start after removal of old queue records (`:333-368`), retained follows/position after deletion of the old replay list (`:392-411`), and new old-writer card/replaced follows after rollback (`:427-449`). Its table at `:150-189` enumerates taken-marker versus conversation-row shapes, including a torn rollout tail; that is not a torn sent-file matrix. These new selections cover exactly first upgrade and rollback/re-upgrade with real old queue histories, plus isolated broken JSON beside valid history. They do not claim deleted-queue/replay permutations, missing-runs objects, unreadable directories, all hook-row shapes, or a kill between every legacy file write. Existing selectors/package tests remain separate obligations, not substitutes for this real-host result.

## Remaining prerequisites

The parent must independently review these files, compose them into its frozen driver, qualify that driver serially, generate and bind the narrow control to D, and execute the positive/control selections off-pod. The existing pinned Codex runtime must expose native user companions and its logs SQLite through the ordinary local file layout; the old packed plugin must actually queue each idle person's message and save its real attempt and take marker. Missing genuine evidence refuses setup instead of creating stand-in success. No runtime result exists yet for these new selections.
