# Codex lost controller lane real-host proof

**Selector:** `codex/follows/lost-controller-lane` (`host: "codex"`, `case: "follows"`, `name: "lost-controller-lane"`, `placement: ["local"]`).

- **Mode:** Plain (`held: false`, `base: false`, no proof-hook patch required).
  The standard isolated Codex stack must include the current alternate-origin setting described below.
- **Files:**
  - `/legion/scratch/tmp/tester/later/host-records-codex-lost-lane.ts`
  - `/legion/scratch/tmp/tester/later/codex-lost-lane-wire.py`
  - `/legion/scratch/tmp/tester/later/codex-lost-lane.md`
- **Status:** Candidate run52585722079 refused the fixture's obsolete nested-envelope parser after HTTP200.
  Run52595892909 on D9564 passed the heartbeat role-loss, outgoing-registration, listener-narrowing and stale-frame assertions.
  It then stopped on a fixture receipt-selection error during restart: the first frame had arrived while the host was down, whereas a later real redelivery received `received` and `done`.
  The repaired helper selects a settled matching frame after the same floor, rejects `nak` on every matching copy and retains the exact subject, durable completion, actual-row and model checks.
  The restart stale-lane assertions have not run.
  Neither timeout is a product failure, and no full check or final-D pass is claimed.
  Final D and both genuine controls remain pending.

## What the proof exercises

Two real packed Codex sessions (`holder` = Host A, `rival` = Host B) run against the isolated stack (`host-records-stack.sh` — real Envoy listener, NATS JetStream `ENVOY_NOTIFICATIONS`, Dispatch, and fake secrets broker). No transcript, completion record, or listener answer is forged.

1. **Public-contract controller role and private lane setup:**
   - Unique lowercase project token `hr<12hex>` so `legion-hr<12hex>-controller` passes Go `roles.PatternString` (`^[a-z0-9][a-z0-9_-]*$`), Go `bus.ControllerNoticeRole`, and TypeScript `controllerNoticeRole`.
   - Private lane: `notifications.legion.hr<12hex>.controller`.
   - Independently followed topic (`ownTopic`): `notifications.team.host-records-own-<12hex>`. All posts come from `source_session: "host-records-driver"` via the real listener's `POST /v1/messages/publish` endpoint.
   - Host A claims `legion-hr<12hex>-controller` via its real `envoy_role_set` tool (`HOST-RECORDS-ROLE:<role>`), follows both `lane` and `ownTopic` via `envoy_subscribe`, and receives one live post on each (`recipients === 1`, 1 rollout row, real Codex model request, completion record, `done` reply).
2. **Genuine rival takeover and plugin-side registration check:**
   - Host A's JetStream consumer is paused (`relay.holdMail(hostA.id)`).
   - Before Host B claims the role, a real `lost-lane-unseen-before-takeover` lane post is published with `recipients === 1`, owed to Host A.
     The fixture requires zero deliveries to Host A before takeover and rechecks that it stayed undelivered through the pause.
   - Host B claims `legion-hr<12hex>-controller` via `envoy_role_set` (`GET /v1/roles/<role>` reports `holder === hostB.id`) and follows `lane`.
   - A transparent forwarding HTTP observer (`ListenerGate`) wraps Host A's `envoy.url` without modifying, holding, or forging any HTTP request or response.
   - At Host A's heartbeat (`ENVOY_HEARTBEAT_MS = 5000`), `ListenerGate` records Host A's soft role re-assertion (`POST /v1/roles/set`, `soft: true`, HTTP `409`, `holder === hostB.id`).
   - Host A records `ended[lane]` in `relay-position` (`hostA.recordsPath`) and deletes `roles/<hostA.id>.json`.
   - `ListenerGate` then inspects Host A's outgoing `POST /v1/interests/subscribe` request body after `endedAt` and asserts `topics` omits `lane`, retains `ownTopic`, and draws zero private-stream warnings. This prevents listener-side narrowing or refusal from masking a plugin registration bug.
3. **Listener narrowing and independent plugin cutoff after heartbeat:**
   - After waiting past `endedAt + FOLLOW_CLOCK_ALLOWANCE_MS` (`2_000 ms`, matching `packages/envoy-client/src/host/follows.ts:11`), two posts are published through `POST /v1/messages/publish` while Host A's consumer is still paused:
     - `unseen-lane-hb` on `lane` (`recipients === 1`, delivered by the real listener to Rival B alone, shown once on Rival B with model request).
     - `own-hb` on `ownTopic` (`recipients === 1`, waiting unseen for Host A).
   - Before release, `own-hb` must also have zero deliveries to Host A.
     A delivery before release refuses the run because the pause premise did not hold.
   - Releasing Host A's consumer delivers `own-hb` once with a real model request for Host A's thread.
     The preloss lane post must have zero deliveries, rollout rows, model requests, and completion records on Host A after release, after the heartbeat barrier, and at the final barrier.
     This checks listener narrowing only: the preloss post is never injected directly into Host A and earns no plugin-cutoff credit.
   - The separate postloss `unseen-lane-hb` must have zero listener deliveries to Host A before its direct injection.
   - The proof then takes Rival B's exact real JetStream-stored `unseen-lane-hb` frame (`data`, `Envoy-Subject`, `Envoy-Stream-Id`, `Envoy-Stream-Seq`, `Envoy-Stored-At`) and sends it directly to `notifications.envoy.deliver.<hostA.id>` via `relay.deliverDirectly(...)`.
   - The captured frame's `Envoy-Stored-At` must be strictly later than `endedAt + 2_000 ms`.
     Host A's plugin must answer `done` while writing `0` rollout rows, `0` model requests for Host A, and `0` completion records.
     The fixture rechecks those counts after the live heartbeat barrier and in the final loop.
4. **Unseen waiting posts, stale-frame refusal, and live ordinary follow across restart:**
   - Host A is killed (`hostA.kill()`), then the fixture takes the subscribe-count baseline so no heartbeat captured before the kill can count as a restart registration.
     While Host A is down, `unseen-lane-restart` (on `lane`, `recipients === 1` -> Rival B) and `own-restart` (on `ownTopic`, `recipients === 1` -> Host A known session) are published through `POST /v1/messages/publish`.
   - Host A resumes (`hostA.resume()`).
   - Every post-restart `POST /v1/interests/subscribe` (startup plus at least one post-restart heartbeat) must omit `lane`, include `ownTopic`, and draw zero private-stream warnings.
   - `own-restart` must show once on Host A with a real model request; `unseen-lane-restart` must have `0` listener deliveries to Host A.
   - Rival B's real JetStream-stored `unseen-lane-restart` frame is delivered directly to Host A; Host A's plugin must answer `done` with `0` rollout rows, `0` model requests, and `0` completion records.
     Completion counts are checked again after the ordinary-follow barrier and in the final loop.
   - A post-restart live post `own-live-after-restart` on `ownTopic` must show once on Host A with a real model request, proving the ordinary follow remains alive after restart.
   - Final invariants check: `hostA.interests()` contains `ownTopic` and omits `lane`; `GET /v1/roles/<role>` stays on Host B; `roles/<hostA.id>.json` stays absent; all 5 expected messages remain shown once each; the preloss post and both postloss lane posts remain at `0` rows, model requests, and completions.
     The preloss post must still have zero deliveries to Host A.

## Follow boundary and verdicts

At superseded D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, `packages/envoy-client/ARCHITECTURE.md:109-110` distinguishes two rules:

> A follow that was ended, as a host ends the topics of a role that it no longer holds, stays registered with its saved end: a post stored before the end still shows, and a later one is answered `done` without showing.
> A controller's private lane is the exception: only the holder of its role may read it, so the next registration leaves it out, and a post that the session had not received by then neither shows there nor counts as handled there.

The preloss paused post checks the private-lane exception through the real listener.
The independent postloss frame checks `packages/envoy-client/src/host/follows.ts:41-42`, especially its `until` cutoff after the 2-second allowance.
Confirm those source rules and citations on final D before qualification.

The fixture imports the existing `premise` and `asSetup` helpers from `host-records-codex-code-mode.ts`.
Gate setup and health, host startup and initial role/follow setup, live baselines, broker or publish rejection, recipient counts, the held-mail premise, Rival B's frame capture, frame headers and stored time, and direct-injection setup refuse the run when missing.
Those outcomes are `Refusal`, not a product failure.
The role-loss soft `409`, durable `ended[lane]`, role-file removal, outgoing lane omission, stale-frame rejection and restart recovery remain product assertions or waits.

## Source-bound role-loss notice boundary

- At superseded D (`efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`), `packages/claude-envoy/src/envoy-channel-server.ts:3794-3798` (`reassertRole`) clears `vars.heldRole`, calls `endRole(...)` and deletes `roles/<session>.json`; `3732-3736` (`restoreRole`) calls `endRole(...)` and deletes the same file. Neither calls `showNotice(...)`.
  These are reference-source facts, not a final-D claim.
- In `v42.txt` (lines 5 and 15-16), `c-role-claims`'s "agent is told once that it no longer holds it" requirement is scoped to native checks, while D's relay first-merge gate requires `c-follows` with its role runs at unchanged access.
- `host-records-codex-lost-lane.ts` records every matching role-loss or refused-topic notice row found on Host A into `lost-lane.jsonl` and asserts `roleNotices.length <= 1`.
  Zero notices pass this assertion; it checks repetition only, not whether a notice is owed.
  The superseded D relay source predicts `0`; no run established that count.
  Recheck final D's source and the required notice boundary before acceptance.

## Wiring recipe (scratch driver copy only)

Compose the scratch driver from the current overlay before wiring.
The supplied `compose-d-fixed.4yw_mldx` tree is a helper-contract reference, not current driver output.
The current overlay source is `merged-driver.f6hwlp6j/scripts/e2e/lib/host-records-stack.sh:152-153`:

```bash
listener_gate_origins=$(printf ",http://127.0.0.%s:$port_listener" {2..32})
if [ -n "$access_broker" ]; then broker_listener_env+=(ENVOY_PUBLIC_URL="http://$advertise:$port_listener" ENVOY_PROOF_ORIGINS="${listener_gate_origins#,}"); fi
```

`ListenerGate` binds `127.0.0.17` through `127.0.0.32` on that same listener port.
The wire script requires exactly one copy of the two-line setting before it copies the fixture or changes schedule/import/case entries.
It refuses a stale or changed stack instead of editing the shared stack.

```bash
python3 /legion/scratch/tmp/tester/later/codex-lost-lane-wire.py <scratch-driver-copy>
```

After final D is named, source-bound, packed, and the driver is qualified, run:

```text
codex/follows/lost-controller-lane
```

## Source-bound negative controls (scratch product copy only)

`codex-lost-lane-wire.py` preserves two independent source-bound negative controls before packing `@sjawhar/codex-envoy`.
Their reference anchors came from superseded D (`efafa944`).
Retarget only to a clone at final D's exact SHA: each mutation requires exactly one unchanged source anchor, or exactly one already-applied replacement.
A changed or duplicate anchor refuses mutation; a successful anchor match alone is no qualification.

The plugin is packed from the product commit, and `driver.sh` commits only `scripts/e2e` files over it.
So commit each control's mutation into the product commit that `sched.sh` gets as its PRODUCT argument; a mutation made in the driver tree is dropped and the control stays green.

1. **Registration control (`--fault registration`)** — identical to `/legion/scratch/tmp/infra8612.qSP3vY/parts/controls/D/lost-lane.patch`:
   ```bash
   python3 /legion/scratch/tmp/tester/later/codex-lost-lane-wire.py \
     --control-product <scratch-product-copy> --fault registration
   ```
   - Mutates `packages/envoy-client/src/stream-topics.ts:122` (`if (role !== undefined) return !roles.includes(role);` -> `if (role !== undefined) return false;`).
   - **Expected red, not observed:** `assertPrivateLaneOmitted` throws the exact template below, even if the listener itself refuses to register `lane`.
     At the first check, `${phase}` is `after-heartbeat` and `${lane}` is `notifications.legion.hr<12hex>.controller`.
     ```text
     ${phase}: Host A plugin still requested lost private lane ${lane} in POST /v1/interests/subscribe (topics=${JSON.stringify(capture.topics)}, warnings=${JSON.stringify(capture.warnings)})
     ```
2. **Stale-frame consumer refusal control (`--fault stale-frame`)**:
   ```bash
   python3 /legion/scratch/tmp/tester/later/codex-lost-lane-wire.py \
     --control-product <scratch-product-copy> --fault stale-frame
   ```
   - Mutates `packages/envoy-client/src/host/follows.ts:42` (removes `if (until !== undefined && mail.storedAtMs > until + FOLLOW_CLOCK_ALLOWANCE_MS) continue;`) while leaving `reachesPrivateStreamSubject`, `endFollowsAt`, and listener narrowing intact.
   - **Expected red, not observed:** registration checks pass, then `deliverRealStaleFrameToHost` throws the exact template below when Rival B's real postloss frame reaches Host A directly.
     At the first check, `${phase}` is `stale-frame-after-heartbeat`.
     ```text
     ${phase}: Host A showed a stale private-lane frame after losing controller role (${post.words})
     ```

Both controls are expected to fail in the heartbeat portion, before restart.
Neither qualifies a restart-specific mutation such as losing saved `ended[lane]` on reload.
Host A restarts after its role file is already removed, so this fixture also does not exercise `restoreRole` discovering role loss during startup.
The restart assertions are coverage awaiting a positive run, not mutation-qualified restart proof.
No positive or control result is claimed here.


## Evidence files written per run

Under the scenario `dir`:
- `lost-lane.jsonl` — phase transitions, preloss publication and pause checks, role claim/refusal captures, `endedAt`, post-heartbeat and post-restart subscribe lists, stale-frame replies, final interests, and role-notice count.
- `listener-gate.jsonl` — every unmodified `POST /v1/interests/subscribe`, `POST /v1/roles/set`, and `GET /v1/roles/<role>` from Host A with HTTP statuses and listener warnings.
- `holder/` and `rival/` — full Codex rollouts, `codex-host-records/<id>.jsonl`, `served-by.jsonl`, and captures (`before-role-loss`, `after-heartbeat-and-stale-frame`, `after-restart-final`, `rival-final`).

## Runtime prerequisites and unknowns (not executed here)

- Off-pod real-host environment capable of running two simultaneous real packed Codex sessions (`holder` and `rival`), NATS JetStream, Envoy listener, Dispatch, and fake secrets broker (`host-records-stack.sh`).
- Final D is still pending.
  Build packed `@sjawhar/codex-envoy` from that exact SHA for the positive run, then rebuild isolated copies for each source-bound control.
  Results from `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed` do not qualify the repaired final D.
- The repaired driver still needs runner qualification at final D.
- Run52595892909 exercised accepted signed requests through the alternate listener origin, a genuine consumer pause and a soft role409 naming Rival B.
  Those observations are on candidate9564, not a carry to a later final product.
- Both independent controls must reach their named product assertion and go red, rather than refusing on a premise.
- The restart assertions and both genuine controls remain unrun.
  Each final control must reach its named product assertion, not a setup refusal.
