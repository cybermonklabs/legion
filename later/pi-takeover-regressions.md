# Pi takeover regressions

These fixtures exercise reviewer points 5 and 7 on the real pinned Oh My Pi process with packed plugins, the relay listener, JetStream and Dispatch.
They add no product changes and assert no model echo.
A stored user/card row is the counted effect; a real relay `done` is the settlement.
No host, build, type check, test, formatter or control run was started while preparing these files.
All runtime outcomes remain untested.

## Files and registration

The three assigned scratch files are:

- `T/later/host-records-pi-takeover-regressions.ts`
- `T/later/pi-takeover-regressions-wire.py`
- `T/later/pi-takeover-regressions.md`

Here `T` is `/legion/scratch/tmp/tester`.
The TypeScript file is copied to `scripts/e2e/lib/host-records-pi-takeover-regressions.ts` in the composed driver.
After the existing `wire.py` has run, add this preparation call before the parent's single bundle/type qualification:

```sh
python3 "$T/later/pi-takeover-regressions-wire.py" register "$X/scripts/e2e/lib"
```

The wire requires exactly one existing receipt import and one schedule-table opener.
It refuses duplicate imports or selectors.
It changes only the composed driver's `host-records-pi-schedules.ts`, not a product file.

All selectors use `--host pi --case upgrade --base e513b78e3ce5e4e8634d380a7c1c4c6afdd88197` and local placement.
The storage suffix selects storage explicitly, independently of `HOST_RECORDS_PI_STORAGE`.
The SQL cases use the actual session database from a local pinned Pi process; they are not pod-replacement proofs.

| Exact selector | Storage | Exported runner |
| --- | --- | --- |
| `upgrade/github-source-takeover-file` | file | `piExternalSourceTakeover(..., "github", "file")` |
| `upgrade/github-source-takeover-sql` | SQL | `piExternalSourceTakeover(..., "github", "sql")` |
| `upgrade/slack-source-takeover-file` | file | `piExternalSourceTakeover(..., "slack", "file")` |
| `upgrade/slack-source-takeover-sql` | SQL | `piExternalSourceTakeover(..., "slack", "sql")` |
| `upgrade/agent-person-key-second-takeover-file` | file | `piAgentKeyAtSecondTakeover(..., "file")` |
| `upgrade/agent-person-key-second-takeover-sql` | SQL | `piAgentKeyAtSecondTakeover(..., "sql")` |

A single example selection, to be run by the parent on its chosen remote route, is:

```sh
bun scripts/e2e/host-records-relay.ts \
  --host pi --case upgrade \
  --schedule github-source-takeover-file \
  --base e513b78e3ce5e4e8634d380a7c1c4c6afdd88197 \
  --evidence-dir /outside-checkout/new-empty-evidence
```

## Point 5: an external source event after the upgrade

Each GitHub/Slack case starts the packed plugin from main `e513b78e3ce5e4e8634d380a7c1c4c6afdd88197` on the pinned real Pi executable.
The session follows an actual source topic; GitHub uses the production `.pr.<number>` form.
The existing `Relay.publish` publishes the source envelope into real JetStream, as an external publisher does, and the listener brings it to Pi.
GitHub and Slack are not simulated as an agent's text claiming their name.
The fixture checks the captured relay envelope's source, source event ID and eligible key, plus the actual stored card header's source and event ID.
It waits for exactly one row and `done`, and checks that main wrote a real `envoy-replay-delivered` entry and no candidate host records.

The real session resumes with the candidate packed plugin through `Scenarios.changeBuild`.
A fresh event of the same source must show once, settle, and acquire a confirmed candidate completion before the regression probe is sent.
That candidate-handled event is replayed under a new `event_id` first and must still have exactly one row.
Both replay publications explicitly set `source_session: undefined`, overriding `Relay.publish`'s default agent sender so the stored external event does not gain a sender.
For each captured replay, the fixture compares the complete received envelope to its original with only `event_id` normalized.
The original main-handled envelope is then published again to the same real source topic, changing only `event_id`.
Its `source_event_id`, dedupe key, words and every other envelope field stay unchanged.
`Relay.copyAt` identifies the actual new stream sequence, so an old delivery cannot satisfy either replay.
Before the deciding row count, `replayed-external-source.imported` must hold an actual `legacy-unknown` completion for the original source/event ID whose conversation evidence points to main's saved card.
The candidate must answer the target frame `done` while the original event still has exactly one stored row.
No fixture injects a completion or changes the saved conversation.

The behavior failure that qualifies this control is:

> An external source event handled by main showed again after takeover under a new event_id

The fresh event and its new-event-ID replay companion must already have passed.
A setup failure, refused source, missing saved legacy key, changed non-event field, missing imported completion, missing new sequence or timeout is not the negative-control result.

## Point 7: an agent topic card cannot hide an unseen person's message

This case uses main, candidate, main again, and candidate again on one actual session and journal.
The fixture creates the older recorded-only attempt through main's real behavior; it does not append or rewrite an attempt fixture.

1. Main follows a team topic and handles an ordinary message, establishing a live consumer and used conversation.
2. Before pausing, the fixture reads and records every matching consumer and requires `num_ack_pending === 0`, since a listener can recreate a consumer with an outstanding acknowledgement.
   `Relay.holdMail` then pauses the real session consumer.
   The fixture records the exact consumer names, `paused` state and future `config.pause_until`.
3. A real busy model request holds main's reply, as in frozen `host-records-pi-upgrade.ts:handledBefore`.
   Dispatch creates a real person's direct message and attempt 1.
   The exact stored Dispatch envelope is read from JetStream and handed to actual Pi through existing `Relay.deliverDirectly`, because the listener consumer is intentionally paused.
4. Main itself must write `envoy-dispatch-handled-attempt` for that actual message ID and attempt 1.
   The fixture proves there is no saved person row, no matching typed row, no Dispatch-attributed card, no taken/command receipt, and no model request containing the person's words.
   The first frame must still be held.
5. The session upgrades to candidate without delivering the person frame again.
   It must initialize its records, must not have a person completion, and must still show no person effect.
6. While the first candidate is running, a real call to `POST /v1/messages/publish` publishes `source: "agent"` and an actual `source_session`, on the followed team topic, with the chosen key `agent.<actual-session>.<actual-person-message-id>:steer`.
   The raw envelope is fetched from JetStream and handed unchanged through the existing direct-relay helper to that actual candidate.
7. The first candidate must save exactly one real malicious-topic card, answer `done`, and commit its actual completion.
   Its saved header must name the actual agent sender and its own event and must not carry a Dispatch section.
   Its real `details.envoyIdentity.source` must be `agent`, and `details.envoyIdentity.dedupeKey` must equal the colliding person key.
   Neither `details.envoyIdentity.person` nor `details.dispatchMessageId` may exist.
   The card's ordinal must follow the authentic recorded-only attempt.
8. The session rolls back to main with the consumer still paused.
   Main handles one fresh ordinary agent message and must write its actual `envoy-replay-delivered` entry.
   That authentic new legacy entry triggers a second takeover after the next upgrade.
   No card or saved key is rewritten.
9. The session upgrades to candidate again while the real consumer remains paused.
   The fixture records all resulting completion records in `second-upgrade-imports`, plus the target person's `prematurePerson` completions and the subset `attributedPerson` whose `legacy-unknown` conversation evidence points to the real agent card entry.
   It again proves no earlier person effect.
10. A fresh genuine person's message is created on real Dispatch, fetched from JetStream, and handed unchanged to the real candidate host.
    It must show once, settle and have a confirmed completion.
11. Immediately before the target frame, the fixture checks the pause, absence of all earlier target effects and absence of uncontrolled relay copies again.
    The exact original Dispatch envelope for the recorded-only attempt is then handed to the candidate.
    It must settle and produce exactly one actual person card with Dispatch attribution.
    The malicious card and fresh companion must each remain one row.

Every upgrade/rollback checkpoint reads the real pause state.
The existing `MAIL_HOLD_MS = 600_000` is one pause window across all three restarts; no stage silently extends it, and expiry remains a setup refusal.
A changed consumer name, expired/missing pause, natural relay copy, or earlier person effect refuses the setup.
These refusals cannot count as a positive pass or as a qualifying control failure.
Cleanup attempts to stop the actual Pi host before releasing the consumer pause, records cleanup errors separately, and preserves the first behavior/setup failure rather than replacing it with a cleanup failure.
If the initial pause check fails, the fixture attempts to release that pause before rethrowing the check failure.
No product hook, fabricated card, saved attempt manipulation, injected completion or SQL data edit is used.

Main cannot supply the malicious card's chosen key in its legacy card details.
Its `handCard` calls `ledgerIdentity`, which retains a dedupe key only when `dedupeKeyNamesItsEvent` accepts it.
An agent's `agent.<session>.<person>:steer` key does not pass that classifier.
The first candidate does keep the complete real handled identity in `details.envoyIdentity`, so the fixture creates the malicious card there, then uses an authentic normal main write during rollback to trigger the second takeover.
Attributing the malicious saved key to main would be a fabricated setup; this fixture does not do that.

The behavior failure that qualifies this control is:

> Agent-topic card hid an unseen person's message at the second upgrade

For that result, the real agent card, zero-earlier-effect evidence and all pause checkpoints must exist, the fresh real person companion must already have passed, and the target frame must have received `done` while its stored-row count stayed zero.
The recorded `second-upgrade-imports.attributedPerson` must include a `legacy-unknown` completion for the actual target person's message, attempt 1, `steer` mode and session target, with conversation evidence row equal to `attackCardEntry`.
Without that attribution, a hidden person is a setup refusal, not the requested control failure.
On a repaired run, `second-upgrade-imports.prematurePerson` must be empty and the genuine target card must show once.
A timeout waiting for `done` does not qualify.
The requirement is R7's source boundary and R2's rule that a recorded attempt alone hides nothing, not an assertion that an agent is untrusted or should be prevented from choosing ordinary publish keys.

## Genuine negative control

Use unchanged product `a284c746e1291d489bf8e5fdcd6be17253790366` for all six controls.
Compose the identical new driver and fixture onto it without a proof patch or product mutation.
This is the reviewer's known-broken product, not an assertion that this new live fixture has already reproduced its failure.
The repaired product's immutable commit is still required from the parent.

After making positive and control driver commits, the parent can record their binding without starting a host or build:

```sh
python3 "$T/later/pi-takeover-regressions-wire.py" controls \
  --repo "$W" \
  --product "$REPAIRED_C" \
  --driver "$POSITIVE_DRIVER" \
  --control-driver "$A284C746_DRIVER" \
  --out "$T/later/takeover-control-pair"
```

This checks full immutable refs, permits driver differences only under `scripts/e2e/`, compares six relevant product sources byte-for-byte between each product and its driver, and requires byte-identical new fixtures.
It checks all six registration anchors in each driver and four exact defective-source anchors on `a284c746`.
It writes `manifest.json`, `positive-selections.json` and `control-selections.json`; it neither modifies a product nor starts work.
The manifest names the expected behavior failures, source/fixture hashes and nonqualifying setup outcomes.
The parent must run matching positive and control selectors for both file and SQL.

## Per-case runtime records

Each runner writes `takeover-regression.jsonl` in its own case directory, separate from the shared relay log.
Every record carries session ID, process-generation number, storage and timestamp.
The host captures include the original full journal and actual host logs.

| Record stage | Meaning and required fields |
| --- | --- |
| `main-handled` | Point 5 source/topic, exact main envelope, stored source header/details and actual legacy delivered entries |
| `positive-companion` | Actual fresh external/person envelope and card or person ID; emitted only after one row, `done` and confirmed completion |
| `positive-replay-companion` | Candidate-handled external event replayed under a distinct event ID, with every other parsed-envelope field equal; one row and actual `done` already observed |
| `replayed-external-source` | Original/new-event envelopes, new stream publication acknowledgement, companion identity and actual imported `legacy-unknown` completion tied to main's saved card |
| `settled-effect` | Exact incoming envelope/reply, real relay answers, counted entry IDs/timestamps and expected count, saved before the deciding count assertion |
| `consumer-before-pause` | Actual matching consumer info before pausing; every `num_ack_pending` must be zero |
| `consumer-pause` | Point 7 stage name and actual full consumer info at that point |
| `authentic-legacy-attempt` | Actual Dispatch person ID, original JetStream envelope/sequence, genuine main attempt entry, and `fabricatedSavedState: false` |
| `no-earlier-person-effect` | Target person ID, stage, any matching saved/typed/attributed/taken rows and count of matching model requests; every recorded precondition must be empty/zero |
| `authentic-agent-key-collision` | Actual agent publisher response, raw stored envelope/sequence, chosen person key and saved malicious card source header/details |
| `rollback-fresh-legacy-state` | Fresh real normal message handled by rolled-back main and its actual legacy delivered entries, which cause the second takeover |
| `uncontrolled-relay-copies` | Any natural frames since the pause; this must be empty |
| `second-upgrade-imports` | Actual second-takeover completions, target person completions in `prematurePerson`, and exact agent-card-linked subset in `attributedPerson`; the repaired run requires none, while a person control red requires the linked subset |
| `genuine-person-shown` | Actual target person card entry ID, Dispatch header and stored details |
| `pass` | Emitted only after the final real-row assertions and capture |
| `cleanup-error` | Cleanup operation and error; recorded without replacing an earlier behavior/setup failure |

Point 7 also writes `takeover-person-dispatch.json` on a positive run, preserving the real Dispatch thread.
Its final capture runs before host cleanup on failures as well as success.
The common runner still owns its normal source manifests, release-pack hashes, logs, results and final verdicts.
The parent's result reader must require those records and the named behavior failure; the presence of a fixture-created file alone proves nothing.

## Source and API evidence

These references describe the sources read while preparing the fixture, not exercised runtime results.
Use immutable product paths when rereading the repair.

- `e513b78e3ce5e4e8634d380a7c1c4c6afdd88197:packages/pi-envoy/extensions/envoy.ts`, `acceptedUserTurn`, writes `envoy-dispatch-handled-attempt` with `{ attempt, message_id }` before the Dispatch accept call.
  Frozen `scripts/e2e/lib/host-records-pi-upgrade.ts:121-205` drives the same busy-reply, saved-attempt/no-line boundary and expects a card after upgrade.
- `e513b78e3ce5e4e8634d380a7c1c4c6afdd88197:packages/envoy-client/src/delivery-ledger.ts`, `ledgerIdentity`, omits ineligible agent dedupe keys.
  Main's `installCards:handCard` calls it to construct saved details.
  `a284c746e1291d489bf8e5fdcd6be17253790366:packages/pi-envoy/extensions/envoy.ts`, `handCard`, additionally saves `envoyIdentity: identity`, preserving the real source and chosen key.
- `a284c746e1291d489bf8e5fdcd6be17253790366:packages/pi-envoy/src/record-takeover.ts`, `printedCards`, imports the saved dedupe key, and `personTraces` takes a card with a key beginning `agent.<session>.` as a shown-person trace without checking `identity.source`.
  Its `takeOverRecords` checkpoints older entries, so the test really needs a rollback and a second upgrade.
- `a284c746e1291d489bf8e5fdcd6be17253790366:packages/pi-envoy/src/host-records.ts`, `cardIdentity`, reads legacy card source from the real printed header and retains `details.dedupe_key`.
  A new-host `envoyIdentity` is not fabricated to substitute for a legacy card.
- `packages/contracts/src/envelope.ts:22-43`, `dedupeKeyNamesItsEvent`, accepts `github.<source_event_id>`, `github-ci.<source_event_id>` and `slack.<source_event_id>` only with the matching source event ID.
  `packages/envoy-client/src/host/identity.ts`, `commandKey` and `identitiesMatch`, apply that rule to source-scoped records.
- `packages/envoy/cmd/listener/api.go:1029-1171`, `publishHandler`, accepts an ordinary agent's explicit `dedupe_key` and constructs the real publication from it; the reserved-key restrictions do not reserve `agent.<session>.<person>:steer` on an ordinary team topic.
  The same route refuses external publisher-owned sources and lanes, so the point 5 source publisher uses real JetStream through the existing relay helper, not this route.
- Frozen `scripts/e2e/lib/host-records-relay-wire.ts:209-219`, `person`, calls the real Dispatch endpoint.
  `:305-327`, `publish`, uses JetStream and records the real acknowledgement.
  `:328-357`, `deliverDirectly`, publishes the raw frame on the actual Pi relay subject with a fresh reply and stream metadata.
  `:385-395`, `copyAt`, binds the observed copy to the real stream sequence.
  `:401-417`, `holdMail`, pauses/resumes the actual session consumers, and `:532-545`, `done`, observes a real reply and refuses `nak`.
- Frozen `scripts/e2e/lib/host-records-pi-host.ts:105-148` reads the actual file or SQL transcript; `:37-46,65-81` select storage and the packed plugin at launch.
  `host-records-pi-scenarios.ts:147-149` counts rows projected from that journal.
  `host-records-scenarios.ts:669-678`, `changeBuild`, kills/resumes the real session with the chosen packed plugin.
- Installed `@nats-io/jetstream@3.5.0/lib/types.d.ts`, `ConsumerAPI.pause/resume`, returns the pause state.
  `lib/jsapi_types.d.ts`, `ConsumerInfo.paused` and `ConsumerConfig.pause_until`, expose the checked state; the server must be NATS 2.11 or newer for the `paused` field.
- `scripts/e2e/lib/host-records-pi-agent.ts:104-145` launches actual `omp` in RPC mode, checks the pin, loads the packed extension and uses the real file/SQL session storage.
  The scripted model only keeps a real request busy and supplies ordinary replies/tool requests; it decides no test verdict.

## Untested prerequisites and possible contract gaps

- The parent's final repaired immutable C ref, composed driver and release-pack source records are not yet supplied here.
- The parent must perform its single bounded bundle/type check after integration, then run all six repaired cases and their unchanged-`a284c746` controls remotely.
- Main's busy-reply path must actually produce the authentic attempt before any visible person effect on both stores.
  If this pinned harness no longer has that boundary, the fixture fails its setup; do not inject a saved attempt to turn that into a pass.
- The real per-session consumer pause must survive every actual main/candidate restart without replacement, auto-resume or another consumer delivering the same session's mail.
  The fixture records and checks that premise, but its survival has not been observed.
  If the listener resets or replaces it, the result is a setup refusal and this exact live adversary remains unproved until a faithful transport hold is available.
- The test listener must permit the ordinary authenticated-test-rig agent publication path to choose this ordinary team-topic key and preserve the sender and key in the stored card.
  A route refusal or altered source/key is a setup failure, not evidence that takeover respected R7.
- Direct host delivery of an actual already-stored Dispatch envelope must preserve the authentic recorded-only path.
  It intentionally supplies no first-handling proof; the existing helper and Verification allow host-direct replay, but an unforeseen Dispatch/harness refusal must not be counted as the requested negative control.
- A fresh same-source event and its correct new-event-ID replay, or a fresh genuine person, must work before the corresponding regression failure qualifies.
- No product proof seam is required by these cases.
  If the parent chooses an instrumented product for unrelated bundled cases, it must bind and review that patch separately and avoid attributing its failure to this control.

## Fresh-reader briefing

Read only `host-records-pi-takeover-regressions.ts`, this document, `pi-takeover-regressions-wire.py`, and the exact source/API references above.
Decide whether the six selectors prove the two stated behaviors on actual pinned Pi with packed main/candidate plugins.
Check these points without accepting the fixture's descriptions as evidence:

1. Can each new-event-ID GitHub/Slack replay reach the actual upgraded host with every other envelope field unchanged, and does the candidate-handled replay companion pass before the imported-main target is tried?
2. Does main itself produce the target person's exact ID/attempt with no saved row, take, command or model-visible effect before the first upgrade?
3. Is the malicious card a real source-agent topic publication through the public listener route, with the chosen person key and real non-Dispatch stored header?
4. Are matching consumers free of pending acknowledgements before pausing, does the pause hold across the first upgrade, rollback and second upgrade, and can uncontrolled frames or setup timeouts be mistaken for a control failure?
5. Is a hidden-person control red tied to `second-upgrade-imports` evidence naming the real attack card, while the repaired run requires no premature person completion and shows its real target card after the companion?
6. Are repaired and unchanged-`a284c746` control products bound to the same fixture and selectors without a hidden product mutation?
7. Are file and SQL counted from their real journals and are all runtime claims still marked untested until the parent runs them?

Return blockers with exact source evidence; do not replace an unavailable live setup with fabricated transcript/card/completion state.
