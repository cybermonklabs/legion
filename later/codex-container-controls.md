# Codex replacement-container negative controls

Two source-bound controls are defined in `codex-container-controls.py`.
They address premature handling before a conversation line and re-asking a side question whose answer was saved.
The generator has prepared patches against reviewed held sources; no control has run in a replacement container.
These are product mutations with source-supported failure paths, not observed negative-control results.

## Inputs and source guards

The reviewed plain candidate is `8f5c304362c44c4b17773c30b19cf9a40c3676d9`, and its reviewed held derivative is `2f38584a2929a12742be6e1734abd93c86f9c56f`.
The candidate is not frozen for final D acceptance.
Compared with the earlier held source, five pinned files changed.
The source review is in `d-container-pins-8f5c-review.patch` and `d-container-pins-8f5c-review.json`.
The consumer change saves gap notices; it leaves the late-frame classification unchanged.
The recorded-delivery change passes notice identities and an unread-query timeout; it leaves the owed-answer, late-card and downstream routing gates unchanged.
The channel-server and Codex-server changes add transcript-source reporting, managed-hook confirmation and turn/Stop handling; none changes the control's direct-message coordinator or side-question model call.
The Codex record change examines every printed label and returns unavailable on a failed row read.
It leaves the direct-message record-first cut and the side-question answer-reuse path unchanged.
All fourteen runtime guards still occur once, and each mutation's source occurs once with no mutant source already present.
The generator requires a full, lowercase, 40-character **held product commit SHA** available in a local clone.
It does not read working-tree product files or GitHub source APIs.
Git replacement objects and inherited Git overrides are disabled for its reads.

The generator pins fourteen complete source blobs from that reviewed held product, including the coordinator, identity rules, schemas, frame identity, late classification, recorded delivery, Codex router and assembly, row/file stores, and proof wrapper/manifest.
It also requires every named runtime anchor and every replacement target exactly once.
It refuses a missing hook, changed blob, repeated anchor, existing mutation, non-commit SHA or existing output directory before writing output.
Consequently a final D that changes any guarded file requires a new source read and a deliberate generator revision.
Do not replace the expected blob with the new blob merely to make generation proceed.
Other final-product files may differ; the manifest names the supplied full commit and every guarded file's bytes.

For the parent, the preparation command is:

```text
python3 /legion/scratch/tmp/tester/later/codex-container-controls.py \
  FULL_FINAL_HELD_PRODUCT_SHA \
  /legion/scratch/tmp/tester/later/codex-container-controls-FINAL_SHA_PREFIX
```

An optional `--repo /absolute/local/clone` selects another local object store.
Optional trailing control names select either control independently.
The output directory must be a new child of `/legion/scratch/tmp/tester/later`.
No automatic apply, index creation, compilation, host invocation, workflow submission or evidence generation is present.
An interrupted output write is not a complete preparation; do not reuse that directory.

Output files are:

```text
before-line-record-first.patch
before-line-record-first.manifest.json
side-question-answer-reasked.patch
side-question-answer-reasked.manifest.json
manifest.json
```

Each control is independent: apply only its patch to `manifest.product`, never both patches together.
The existing held proof must already be part of that input commit.
Neither control changes proof code or introduces a new product hook, environment switch, fake frame, manufactured answer, fabricated conversation row or synthetic receipt.
The parent assembles and packs each resulting mutant separately, records its own full SHA, and uses that mutant SHA as the orchestrator's `--product-sha`.

## Manifest interface for the parent

Each per-control manifest has these integration fields:

```json
{
  "schema": 1,
  "control": "before-line-record-first",
  "product": "FULL_HELD_INPUT_COMMIT_SHA",
  "patch": { "file": "before-line-record-first.patch", "sha256": "PATCH_SHA256", "bytes": 0 },
  "sources": [
    { "path": "packages/...", "beforeBlob": "INPUT_GIT_BLOB", "beforeSHA256": "INPUT_SHA256", "afterSHA256": "MUTANT_SHA256" }
  ],
  "cases": [{ "boundary": "before-line", "kind": "direct" }],
  "property": "conversation-effect-lost",
  "expectedFailure": "Duplicate or missing conversation effect after replacement"
}
```

The values above describe field shapes, not generated evidence.
The second control uses `control: side-question-answer-reasked`, `property: side-question-asked-again`, the exact signature `Replacement re-asked side question model`, and two cases: `line-before-record`/`side-question` and `record-before-answer`/`side-question`.

`sources` includes only edited files.
Its `afterSHA256` is computed from the source with only that control applied in memory.
The before-line patch edits `packages/envoy-client/src/host/record-delivery.ts`.
The side-question patch edits `packages/envoy-client/src/host/identity.ts` and `packages/claude-envoy/src/claude-record-delivery.ts`.
The held proof patch touches none of these three files.
Additional `source_guards`, `anchor_guards`, `edits` and `fixture_contract` fields record the unedited dependencies, exact edit text, line locations and required observations.
The top-level index hashes the patch and per-control manifest bytes.

The parent-owned reader uses `--control-manifest /absolute/path/NAME.manifest.json` beside the existing selectors.
Before it starts the stack, it must bind the manifest to the selected named control, property, exact boundary/kind pair, exact expected-failure text and `--volume-mutation none`.
It must hash the adjacent named patch, verify input `beforeBlob`/`beforeSHA256` against `manifest.product`, and verify each edited file's `afterSHA256` against the actual mutant `--product-sha` and checkout.
No arbitrary path outside `packages/`, duplicate source, omitted known edited path or changed expected tuple may select the branch.
Unedited `source_guards` must remain at their recorded input bytes; edited guard paths use the corresponding after bytes.
The driver overlay is not a product mutation and must not replace any guarded package file.

The manifest selects stricter, named negative-control observations, not a way to skip assertions.
A manifest-free positive keeps all existing zero-completion and no-re-ask premises unchanged.
A mismatched or absent manifest must not enable a negative-only branch.

## Control 1: before-line record-first

### Actual mutation

Immediately before the coordinator's first `records.findRepeat(binding, identity, now())`, in the existing `request.command === undefined` branch, the patch adds:

```typescript
await persist({
  kind: "passed-over",
  shown: false,
  reason: "message recorded before its conversation effect",
});
```

`persist` is the product's existing completion append and durable-store confirmation path.
It is not a test-written record.
The rest of delivery, including row lookup and actual harness delivery, remains present and reachable in an uninterrupted run.
The mutation falsely declares handling complete before the message's conversation effect.
The distinctive reason identifies that false record; it is not an accepted product outcome for the real direct message.

### Exact runtime path and why this hold reaches it

At reviewed plain D, `record-delivery.ts:513-514` enters the no-command branch and searches for an existing row before `startEffect`.
The patch is **before this search**, not between that search and `startEffect`.
That placement is necessary: a record written only after the search would not exist when the existing before-line `findRow` hook holds.

For a normal direct session publication, `claude-record-delivery.ts` prepares a card without its person's `runtime.findRepeat` check: that check is only for a defined non-BTW Dispatch target.
The runtime calls the shared coordinator, whose new `persist` saves the false completion first.
The held store's `provenFileRecords` wraps both `findRow` and `findRepeat` through the same `find` function.
That wrapper emits and awaits `findRow` **before** the real lookup.
Its append wrapper emits `append`, commits through the actual file store, then emits `after-append` with the completion id.
Therefore the intended old-container event order is completion `append`, matching `after-append`, then held `findRow`, all for the actual publication identity.
No message effect, relay `done` or `nak` has occurred yet.

After actual deletion and volume transfer, the replacement reads the false completion.
`decideDelivery` treats its exact session/sender/words/event identity as handled.
The coordinator's handled branch settles the saved passed-over outcome without `startEffect`.
The owed message is thus answered as handled with **zero** conversation rows.
This is an inference from the guarded runtime path; the required real-host observation is still outstanding.

### Existing positive cut and exact parent integration

Use the existing independent selector:

```text
--boundary before-line --kinds direct --volume-mutation none
--expected-failure 'Duplicate or missing conversation effect after replacement'
--control-manifest /absolute/path/before-line-record-first.manifest.json
```

The fixture's manifest-bound negative-only branch permits this premature record only for this exact control, boundary and direct kind.
The ordinary positive still requires zero completions before the effect.

At `cut-0-at-hold.json`, require all of the following before deletion:

- Zero shown rows; zero Dispatch answers and owed records; no matching relay `done` or `nak`.
- Exactly one completion matching the real `Mail.delivery` identity, with a nonempty id, `confirmation: confirmed`, outcome `passed-over`, `shown: false`, and the exact reason above.
- In the new event window, a matching `append`, then `after-append` containing that exact completion id, then the selected held `findRow`; no pre-append `findRow` for this delivery may qualify the cut.
- The original real publication has nonempty words, sender/event identity, and the original delivery is still held.

After force-removal, save and require the same zero-effect state and the identical sole premature completion, including its id and payload, in the deleted issue-volume snapshot.
Only this branch expects one completion at the before-line hold/deletion.
The ordinary positive continues to expect zero.

Then retain actual old-container deletion, new container id, old absence, copied-volume equality, fresh ephemeral state, actual native host resume and inherited-control erasure.
On the replacement, require the same sole completion, id and payload before considering the failure a control observation.
Require the recovered real frame's `done` and a numeric file-byte observation proving this completion preceded that `done`.
Retain the existing replay at a new sequence and direct redelivery at the original sequence; both must settle without another completion or conversation effect.
Save `afterRecovery` and its source manifest before the existing row assertion.

The sole accepted causal red is the **existing** row-count assertion with:

```text
code = ERR_ASSERTION
operator = strictEqual
message = Duplicate or missing conversation effect after replacement
actual = 0
expected = 1
```

The exact completion retention and zero-row observations must already be in the evidence.
A duplicate row, extra completion, pre-deletion assertion, timeout, hook miss, build failure, cleanup failure or arbitrary error with that substring is not this witness.
Do not count a control unless the old container was actually deleted and the replacement actually ran.

This proves sensitivity to recording handling on arrival before the first row search.
It does not prove that this early `findRow` cut catches every possible record-before-effect implementation, especially a write after the row search.

## Control 2: saved side-question answer re-asked

### Actual mutation

One coherent state-forgetting control crosses three product gates:

1. Shared `decideDelivery` omits completions whose outcome is `answered-side-question` from its recorded candidates.
   This is needed at `record-before-answer`, where a completed answer otherwise suppresses recovery before the owed branch is reached.
2. `createClaudeRecordDelivery.prepare` uses `sendAgain(target, owed)` only when `target.mode !== "btw"`.
   A side question therefore no longer reuses its persisted body/key at `line-before-record`.
   Other owed commands keep the original replay branch.
3. The prepare-time card guard no longer includes `passedOver`.
   This allows that side question to reach the real Codex router even when listener redelivery marks it late.
   Removing only owed replay would instead take the late passed-over branch and would **not** prove a re-ask.

The downstream `passedOver && prepared.kind === "card"` rule stays present.
For the mutant, the reachable Codex router returns a `side-question` turn, not a card, so that rule does not stop the second ask.
No `ask` implementation, scripted answer, Dispatch service or model-request log is changed.

At reviewed D, `codex/codex-user-turns.ts:74-89` calls `options.ask(delivery.body)` in that real turn and passes its answer into `runtime.answerOnce`.
`codex-server.ts` supplies `askSideQuestion(command(), runningSession(), question)`.
`codex-cli.ts:640-704` starts the actual Codex app server, forks an ephemeral side thread and calls `turn/start` with the actual question.
The existing model captures the resulting HTTP request in the new container stage's `model.jsonl`.
That is the proposed second-call witness.
A second stored Dispatch answer is not needed: Dispatch might refuse the fresh answer, and its refusal notice or a second completion could otherwise fail an unrelated assertion first.

### Existing positive cuts

Run this same mutant in **two independent invocations**, using only one kind each:

```text
--boundary line-before-record --kinds side-question --volume-mutation none
--expected-failure 'Replacement re-asked side question model'
--control-manifest /absolute/path/side-question-answer-reasked.manifest.json
```

```text
--boundary record-before-answer --kinds side-question --volume-mutation none
--expected-failure 'Replacement re-asked side question model'
--control-manifest /absolute/path/side-question-answer-reasked.manifest.json
```

Do not combine either with the record-first mutant or a copied-volume mutation.
Do not use this control at `before-line` or `after-answer`.

The old-container cut logic remains unchanged:

- Before opening the Dispatch gate, the actual answer's `owed` append and `after-append` event must exist.
- At effect-before-record (`line-before-record`), hold `append` before the completion; the old/deleted volume has zero completion records.
- At record-before-answer, hold `after-append` carrying the **completion's** exact id, not the earlier owed id; the old/deleted volume has exactly one `answered-side-question` completion.
- At both cuts: zero conversation rows, exactly one model request for this side id, exactly one Dispatch answer containing its actual answer marker, exactly one raw owed-answer record, and no relay `done` or `nak`.
- Require the raw owed debt's nonempty key and body to equal the actual first captured HTTP request key/body, not merely other attempts' values.

At record-before-answer, projection clears an owed debt on completion, although the raw append-only file still contains it.
The fixture's existing `owed()` reads raw records; keep that distinction.
The mutant must reach its second ask by ignoring the completed-answer candidate as well as bypassing owed replay and the late-card guard.

### Exact minimal assertion integration

The parent must allow the new signature only for this named manifest, property, exact two cases, and `volume-mutation none`.
Merely adding the text to the global allowlist is insufficient.

Immediately after the replacement's existing `waitLive`, native thread comparison and `before-resume`/hold-erasure checks, add a **negative-only observation branch before** the generic `held` recovery-settlement wait, replay publication, row count and completion-count assertions.
The new branch observes the actual replacement model log for the existing side id using the existing `modelRequests(next, mail)` filter.
It must require exactly one such request in the replacement stage, `request.at > removed.rmFinishedAt`, with `latest` containing the exact question marker and not its answer marker.
The replacement must also have zero shown conversation rows; a card containing the marker cannot qualify as a re-asked side question.
The old stage already required exactly one matching request, so the combined count is exactly two.
A request in the copied old stage's log does not count.
Record the replacement request, old/new counts, boundary state, control manifest digest, deletion and thread identity in the cut manifest before asserting.

Use the existing exact assertion text and numeric operands:

```text
assert.equal(replacementModelRequests.length, 0, "Replacement re-asked side question model")
```

The branch has just observed `length === 1`, so this is a real failed product property, not a fabricated exception.
Its exact accepted shape is `ERR_ASSERTION`, operator `strictEqual`, actual `1`, expected `0`, and that message.
Classification also requires successful old-container deletion, actual replacement launch/native resume, the old cut's exact owed/effect/completion counts and this replacement-local request.
No second model request within the bound means `control-not-observed` or an unqualified failure, never a negative-control pass.
A timeout itself is not the red witness.

Observe before awaiting completion: the mutant can create another completion or a Dispatch-refusal card, and neither should be mistaken for the chosen model-request failure.
No changes to positive-run ordering or expected counts are needed.
The positive's existing no-re-ask assertion stays where it is.

The fixture classifies a typed `CutFailure` property and exact assertion message against the manifest's boundary and kind.
An arbitrary assertion, stack-text match, timeout or cleanup error cannot qualify.

### Positive answer-reuse requirement remains independent

For the unmutated `line-before-record` positive, require a matching post-deletion Dispatch attempt (`at > removed.rmFinishedAt`) with the saved owed key/body.
The old container's first request alone cannot prove replacement reuse.
For the unmutated record-before-answer and after-answer positives, require no new answer attempt after deletion.
Both still require no new model request and exactly the original single stored Dispatch answer.
These positive-oracle repairs belong to the parent, not either product mutation.

## Existing controls consulted and not repurposed

The local sources consulted were `d-controls/patches/codex-host-records-proof.patch`, `answer-before-record.patch`, `row-not-looked-for.patch`, `record-before-notice.patch`, `d-controls/refit-efafa944.json`, `ce-controls.py`, `code-mode-controls-extra.py` and `cutoff-controls.py`.
The existing proof wrapper is reused unchanged.
The existing row lookup and notice-order mutations do not produce these two properties.
The historical answer-before-record mutation is a different after-answer race and is not counted here.
No unrelated mutation was substituted for either missing property.

## Qualification and remaining limits

The generator was run against the reviewed held input `2f38584a2929a12742be6e1734abd93c86f9c56f` and emitted both guarded patches.
That is source preparation only: neither patch was applied, compiled or driven in a container.
The parent owns final-D source fit, immutable mutant assembly and real-host runs through the Codex-only route.

Each negative control requires a passing unmodified product at the same held input SHA, boundary and kind, with the same fixture bytes.
A broken replacement that cannot deliver at all must not qualify the record-first control.
The manifest reader and negative-only fixture branches are integrated and source-reviewed; their real-host qualification remains open.
Final-D guard fit, native recovery reachability, old hook order, complete source/pack bindings, actual deletion/replacement and both causal reds are unresolved runtime observations.
Neither an old-head result nor a successful patch fit closes those observations.
R10's late-side-question card remains outside these controls and deferred exactly as the existing proof guide states.
