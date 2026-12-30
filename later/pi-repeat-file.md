# Native-file Pi repeat cut

This source-only fixture implements the file cut approved by INFRA-8612's architect in [the native-file placement decision](dispatch://INFRA-8612/comment/965256c2-f5ad-40d5-80b0-79464907eced). It has not been built, type-checked, run, or remotely qualified.

## Scope and provenance

Only `host-records-pi-repeat.ts` is overlaid. `pi-repeat-file-wire.py` prepares that overlay and a separate product-bound negative-control patch. Existing schedule selectors, PiHost, the Pi wrapper, child fixtures, and product source are not edited. The picture-loading repeat implementation is unchanged.

Source adapted from immutable driver `8e51eaae08caf69ef70ae0ec566790a68c1e0ba6`, exported at `c-b409-narrow-source/scripts/e2e/lib`. Its original repeat module SHA-256 is `9844fde6b7098972b433af2dadae09447597ab12523a14cd6c850ff0f206222e`. The frozen product is `b40986ef56c578e16e561fb891a7f379b04260d6`.

The exact runtime pin is `github:cybermonklabs/oh-my-pi@18.18.6-sami.20261226-233647`, as recorded by that driver's `.omp-pin`. Examined source is the matching release tag `v18.18.6-sami.20261226-233647` in `cybermonklabs/oh-my-pi`; retained copies are under `/legion/scratch/tmp/infra8612.qSP3vY/flush-trial/src-pin/`.

| Retained pinned source | SHA-256 |
| --- | --- |
| `session-manager.ts` | `25ffa789de7ed301d67b985ada368650864d82a8729b8c1afa61aa557afd4353` |
| `session-storage.ts` | `b9ff069e022cb0c91ecbb75c53eba34224ab94e81a9bcb03d5f51242be9864bb` |
| `agent-session.ts` | `c90b214d1801ae4cf4659bef1cd6ae1dd2e73eec133c0a4cba5b85f184fd50d8` |

The examined frozen product `packages/pi-envoy/extensions/envoy.ts` SHA-256 is `9731e1ddf06db97d4d19b8b969cd1b46aef05675480e91b1468c375ebaf5c91d`.

## Native order and gate

Product `envoy.ts:4887–4900` confirms the hand-over record before handing the card to Pi. Pi's input `message_end` queues persistence (`agent-session.ts:7296–7300`, `6572–6596`). Custom-message persistence calls `appendCustomMessageEntry`, then `#recordEntry`, then the journal append (`agent-session.ts:6939–6965`; `session-manager.ts:11140–11169`, `6167–6199`, `5599–5635`). Native file `appendSync` writes bytes before it returns (`session-storage.ts:1223–1244`), after which the manager advances the confirmed frontier (`session-manager.ts:5804–5811`). File `flushSyncThenConfirm` normally has no pending confirmation (`session-manager.ts:8850–8854`). Therefore the native file cut has no pre-kill effect; SQL retains its existing effect-already-started order.

The module serializes `beforeFileAppend` into the launched host's `proof/repeat-file-gate.ts`, using the established `beforeAppend.toString()` pattern. PiHost's existing `files` writes this extension and `extensionsBefore` loads it before the product plugin. No separate extension source file or shared-module edit is required.

On `session_start`, a writer opened on a proof-only probe file supplies the native writer prototype. The gate wraps its real `appendSync(line): void` descriptor, including writers already opened during resume. It keeps `appendSync` available with the same argument and return shape; it neither sets `defersSyncPublish` nor changes the manager's confirmation path. Nonmatching appends call the real function unchanged. A matching append records its exact proposed bytes and a copy of the journal, then synchronously waits with `Atomics.wait` before calling the real append. The driver kills the whole run while this wait is active. The target file is removed only after kill, in the shared hold cleanup; a failed setup releases the gate instead. A ten-minute gate expiry is recorded and disqualifies the cut. No refused-write row is added.

The gate does not force a journal flush, truncate a journal, alter a record, or fabricate an effect. Host startup already establishes a real conversation row. If persistence bypasses this native append path, the hold cannot qualify and the fixture refuses rather than claiming the requested cut.

## Storage-specific histories and oracles

Use the unchanged selectors `repeat/killed-after-the-note` and `repeat/killed-before-the-note`. Both still exercise session mail and person mail, followed by later session and person mail.

| Store and schedule | Required kill-time evidence | Replay oracle |
| --- | --- | --- |
| SQL, after-note | Original SQL insert hold; original count-one-before-kill assertion unchanged; message line absent | One warned replay row; total effect count remains one |
| File, after-note | Exact message-line append held before real append; matching hand-over or acceptance-attempt record durable; message line absent; effects zero | One warned replay row; model checks the real counter and performs one real bash/curl effect |
| Either store, before-note | Hand-over or acceptance-attempt note unsaved; message line absent; effects zero | One un-warned row and one real effect |

For every schedule, later mail must follow within the existing 5,000 ms bound, without a repeat warning. The existing 15-second quiet interval and exact-redelivery row-count assertions remain. SQL holds and existing assertions are unchanged. File additionally rechecks each row and warning after exact redelivery and records the supplemental effect-count-stays-one assertion.

`HOST_RECORDS_PI_STORAGE=file` selects the native file path; `sql` selects the original SQL path. Unset storage preserves the old SQL default for these two schedules. Invalid values refuse. Native file placement must be local. `repeat-storage.jsonl`, every `around-the-note.jsonl` row, `actual-storage.jsonl`, and native gate witnesses state the actual store. `repeat-storage.jsonl` also records the runtime pin and expected order; the completed `around-the-note.jsonl` row records the observed order after the kill-time assertions pass.

## Independent witnesses

The driver reads proof files directly while Pi's thread is blocked; it does not request state from the blocked process. State and pid are captured before arming.

- `proof/repeat-file-gate.jsonl`: installation capability, real pid/session/journal path, target id, exact withheld chunk, matching entries, before-append journal byte count and snapshot path, `appendCalled: false`.
- `proof/repeat-file-<target>-before.journal.jsonl`: unmodified journal copied by the gate before its synchronous wait.
- `<session|person>-before-kill-journal.jsonl` and `-after-kill-journal.jsonl`: independent driver copies. They must equal the gate snapshot and each other byte-for-byte.
- `native-file-cut.jsonl`: before/after stages, zero effect count, durable matching note when required, snapshot digest, witness, and pids selected by the existing whole-program kill. The gated pid must occur in `killed-executables.jsonl`; existing kill waits until those processes are dead.
- A qualifying target has no `append-called`, `appended`, or `hold-expired` row before or after kill.
- `<session|person>-restarted-journal.jsonl`: raw native journal after replay and redelivery. Existing Pi row projection independently checks exactly one original row, its warning, and the later rows.

## File-only model behavior and its limit

The original PiModelDoor suppresses every warned `HOST-RECORDS-COUNT` request. That models the SQL history, whose effect has already started, but would leave the approved file history at count zero. The fixture-only `FileRepeatModel` handles only registered after-note file marks. If the actual unread model input contains the warning and the real Model counter is zero, it appends a scripted bash directive to the forwarded model request. It preserves all original messages, logs every actual request's original messages in `file-repeat-model.jsonl`, and uses the existing PiModelDoor tool response and Model bash/curl counter. Nothing is inserted into the product's conversation, records, or persistence path. Before-note file and all SQL model behavior remain unchanged.

The model's counter check can itself suppress a second effect. Consequently count-stays-one is supplemental evidence, not an independent product exactly-once oracle. The independent product assertions are the raw-journal card/warning counts, the durable-note witness, zero effects before kill, the append-not-called witness, and unchanged card counts after exact redelivery. Duplicate requests are retained in `file-repeat-model.jsonl`; they are not removed or hidden.

## Wire commands

After independent source review, the parent can run the source-only wire against a composed lib containing the original immutable repeat module:

```sh
python /legion/scratch/tmp/tester/later/pi-repeat-file-wire.py overlay COMPOSED/scripts/e2e/lib \
  --product b40986ef56c578e16e561fb891a7f379b04260d6 \
  --driver 8e51eaae08caf69ef70ae0ec566790a68c1e0ba6 \
  --fixture-sha256 af9c1ed9aa9e2cbbaa90c99118b7b83586775a0ad89f872d2e5d449d087fa536 \
  --out EVIDENCE/repeat-file-wire
```

The wire requires `--fixture-sha256` from the independent source review and refuses mismatched fixture bytes before writing. The hash shown above identifies these authored bytes; the independent reader must approve that same hash before composition. The wire also asserts the original fixture hash and unique existing schedule, extension-injection, storage, and real-counter anchors before replacing only the repeat module. It writes an exact unified fixture patch and a manifest with `fixtureSha256`, `reviewedFixtureSha256`, the runtime pin, supplied immutable revision labels, and `libClosure`: exact-byte SHA-256 hashes of every `scripts/e2e/lib/**/host-records*` file with the new repeat bytes substituted. `libClosureSha256` hashes that path/hash map serialized as sorted-key compact JSON. The parent must compare both fixture hash fields with the independently reviewed hash and compare the closure with its final qualified composition. It must also bind the revision labels to that composition; the wire does not query Git or establish that binding. The wire does not change schedules, launch anything, or qualify runtime behavior. Parent alone integrates it into driver/matrices after review.

To prepare the real warning-removal control without changing a source tree:

```sh
python /legion/scratch/tmp/tester/later/pi-repeat-file-wire.py control \
  --source-root PRODUCT_SOURCE \
  --product b40986ef56c578e16e561fb891a7f379b04260d6 \
  --out EVIDENCE/repeat-file-control
```

This emits a separately hash-bound patch changing `withRepeatNote` to return its original content and removing its now-unused warning import. It preserves inputs, storage, kill placement, records and effects. Run `repeat/killed-after-the-note` on an isolated patched product, after a green positive companion on identical inputs. Expected behavioral failure is `The message did not come once more with the line that it may be a repeat`. SQL can additionally show the effect run twice. For file, warning/card assertions remain decisive because the model counter may suppress an extra effect. A setup refusal, different failure, absent final verdict, or missing positive companion is not a qualified control result.

## Qualification and failure classification

No local build, test, lint, formatter, host, or runtime command was run. An independent reader must inspect the exact fixture diff and generated extension source. Remote strict qualification must establish the actual pinned writer prototype, `Atomics.wait`, extension ordering, pid and journal-path equality, real bash/curl availability, retained native journal across kill/resume, listener/Dispatch delivery while the Pi thread is blocked, and both full session/person schedules through final redelivery assertions.

Setup refusals include unavailable native writer/capability, wrong placement/storage, missing installation, journal-path disagreement, a hold never reached, a hold released or expired before kill, a held chunk naming another message, or a file-mode initial/later mail send or relay-frame wait that fails because its transport setup is unavailable. Only those send/frame-wait operations are reclassified; cut, card, record, effect, warning, settlement, and later-mail timing assertions remain product results. SQL transport errors retain their original behavior. A setup refusal carries no product verdict. Once the exact gate is witnessed, wrong note durability, a saved message line or changed journal across kill, a pre-kill effect, premature relay settlement, missing/wrong repeat warning, duplicate card, delayed later mail, or an extra counted effect is a consumer-visible product failure; retain its evidence rather than weakening the oracle.
