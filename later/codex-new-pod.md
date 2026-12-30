# Codex replacement-container proof fixtures

Source-only handoff. These changed fixtures have not been built, typechecked, syntax-checked or run. No host, container, CI or product pass is claimed. Main and a fresh reader must qualify the frozen files before the remote run.

## Requirement and scope

[Verification v42](dispatch://INFRA-8612/artifact/verification-md@v42), `c-handled`, requires a real replacement container at four boundaries. Its definition is “a new container that gets the issue volume of the old one and nothing else of it.” The pre-existing idle A/B/absent-volume run is retained unchanged as the default selector. It is not proof of an interrupted delivery.

Inputs used for this source preparation:

- Plain D: `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`.
- Held D: `24c5687e854abfcb4efca613e56efff6f5ac2b44` (plain D plus the existing Codex proof-hook patch).
- Qualified driver supplied by Main: `a97a1d9a21e47f818397dd29cd4cae82d9651ff8`.
- Composed helpers read for the current cut and orchestrator files: `compose-d-origins._i_5aqna/scripts/e2e/lib`.
- Spec v47 and Verification v42 local copies at `/legion/scratch/tmp/tester/spec47.txt` and `/legion/scratch/tmp/tester/v42.txt`.

The joined D head is still pending. Reapply the existing proof patch to that head, repack and requalify there. Do not count a run on these earlier pins as a run on the joined head.

Owned files are `codex-new-pod.sh`, `codex-container.Dockerfile`, `host-records-codex-container-stage.ts`, `host-records-codex-container-orchestrator.ts`, this note, and the new narrow helper `host-records-codex-container-cuts.ts`. No product file, driver builder, matrix or integration script was edited.

## Selectors and product guards

```text
bun scripts/e2e/lib/host-records-codex-container-orchestrator.ts
  --image sha256:IMMUTABLE_IMAGE_ID
  --helper /absolute/checkout/scripts/e2e/lib/codex-new-pod.sh
  --evidence-dir /absolute/new-evidence-directory
  --cpus 2 --memory 2g
  [--product-sha FULL_PRODUCT_SHA]
  [--boundary idle|before-line|line-before-record|record-before-answer|after-answer]
  [--kinds direct,topic,person,side-question]
  [--volume-mutation none|hide-card-keep-record|hide-card-drop-record]
  [--expected-failure QUALIFIED_ASSERTION_TEXT]
  [--control-manifest /absolute/path/CONTROL.manifest.json]
```

`idle` is the default. Cut runs require full `--product-sha` and default to all four message kinds. The controller refuses package/tool-pin/lockfile differences from that product SHA before starting its stack. Source evidence records the actual driver commit, requested product SHA, helper/stage/cut-helper/orchestrator hashes, control source, image ID, pinned Codex binary hash and packed plugin tarball hash. A fresh isolated stack gives each invocation new pack paths; no existing result is reused.

`--expected-failure` and `--control-manifest` select a negative control. The controller refuses, before it makes any evidence, a combination that is not in the table of controls below. `idle` takes neither. `--volume-mutation hide-card-drop-record` needs its expected failure.

The first three cuts require `install.head.namesProofVariable === true`. `after-answer` requires it to be false. Thus a held pack cannot silently substitute for the plain last boundary, and plain product cannot pretend to hold a storage operation. The checks also retain the existing packed-plugin/CLI byte checks, real engine `/proc/.../exe` check and scoped broker-auth check in `CodexHost.start/resume`.

## Exact cuts and independent observations

Each selected boundary uses one chain of `kinds.length + 1` actual containers, with only one native host running at a time. Each recovered container becomes the old container for the next kind. Each cut has its own mail id, event id, completion id, boundary event, row count, Dispatch replies, model requests and relay-answer observations.

| Boundary | Direct, topic, person's message at deletion | Side question at deletion | Product |
| --- | --- | --- | --- |
| `before-line` | Hold `findRow`: 0 conversation lines, 0 completion records, no `done`/`nak` | Same `findRow` hold before the model request: 0 model requests, 0 Dispatch answers, 0 owed/completion records, no conversation line | Held |
| `line-before-record` | Hold `after-confirmRow`: 1 durable line, 0 completion records, no `done`/`nak` | Dispatch has the model's answer once, and the local owed-answer record is durable; hold `append` before its completion record. 0 conversation lines, 0 completion records, no `done`/`nak` | Held |
| `record-before-answer` | First hold `after-confirmRow`; change the control to `after-append`, and require the exact completion id in that hook's `recordIds`. 1 line, 1 completion, no `done`/`nak` | Hold the Dispatch HTTP answer until the owed record and its `after-append` event exist. Select `after-append`, release HTTP, wait for the completion id in `recordIds`. Dispatch holds 1 answer, local completion count 1, no relay `done` | Held |
| `after-answer` | Parent subscribes before publication. Its first matching `done` callback starts force-removal; no prompt, idle or finish-file exchange happens first. After removal require 1 line and 1 completion on the issue snapshot, and completion bytes no later than `done` | Same parent callback. After removal require 1 model request, 1 Dispatch answer, 0 conversation lines and 1 completion | Plain |

The helper maps paths on the host only for observation of the actual issue-volume bind mount. It does not substitute a host adapter, model response or unit store for the packed product. Messages use the real listener/JetStream publication API or real scratch Dispatch person-message API. A topic uses the followed topic, verified during initial stage startup. A person's message uses `steer`; a side question uses `btw`.

For held cuts, the old controller never receives a finish command. It waits live inside the old container; parent calls `docker rm -f -v` through the existing transport. `before-removal-processes.json` must show a non-zombie actual plugin and a non-zombie process whose first argument is the pinned Codex binary. The tmux and Python processes that only name the binary in a later argument do not count. Docker's inspect must show `Running=true` and a positive host PID. The docker-exec controller must exit nonzero and must have written neither a normal result nor a pre-cut failure. No `host.kill()` precedes the cut. Only the final, uncut replacement gets a finish command, a live model barrier, capture, normal host cleanup and a real app-server native-thread resume probe.

For `after-answer`, removal skips extra namespace/process execs to reduce the gap. Docker inspect records the running container immediately before removal. The live native engine/plugin evidence comes from stage readiness. `doneObservedAt`, `rmStartedAt`, `rmFinishedAt`, `doneToRemovalStartMs` and `doneToRemovalFinishedMs` expose the actual gap; the spec gives no numeric limit. Python/docker startup and one Docker inspect still cost time. This is an observable gap, not a claim of an instantaneous cut.

### Why the hooks select these states

At plain D, `packages/envoy-client/src/host/record-delivery.ts` performs `records.findRepeat` before `startEffect`, awaits the delivery effect, persists its completion with `await append`, and only then resolves `work.effect`. `packages/claude-envoy/src/host-file-records.ts` synchronizes its files and directory before returning committed writes. The existing `provenFileRecords` hook wraps those real methods: `findRow` precedes search, `after-confirmRow` follows successful confirmation, and `after-append` follows a committed append. The two-stage sequence is the same mechanism as `crash()` in `host-records-codex-scenarios.ts`; it avoids mistaking a person's acceptance/person-row/queued-input append for its completion.

A side question has no durable conversation line. `codex/codex-user-turns.ts`, `createCodexUserTurnRouter`, asks the model and passes its reply through `runtime.answerOnce`. In `claude-record-delivery.ts`, `answerOnce` saves an `owed` record containing a random idempotency key and reply, then `sendOwed` posts to Dispatch. The coordinator persists the returned `answered-side-question` outcome afterward. Therefore its effect-before-record cut is Dispatch-answer-before-completion, not line-before-record. The existing `DispatchGate` at the stack's approved `127.0.0.2:<Dispatch port>` delays only that HTTP answer until the correct next completion hook can be selected. It stays outside the deleted containers and records every request body and key.

After a crash with an owed answer but no completion, `prepare()` in `claude-record-delivery.ts` checks `owedAnswer(view, identity)` before its late-BTW branch. It sends the saved answer again with the same key/body.

For a side question at the three later boundaries, the fixture reads the key and body from the one `owed` record on the deleted volume, and compares every HTTP answer request that the gate received with them. The first request is no longer compared with itself. It then counts the requests that arrived after `removed.json`'s `rmFinishedAt`:

| Boundary | Answer requests after the deletion | Why |
| --- | --- | --- |
| `line-before-record` | At least 1 | No completion exists, so the replacement must send the saved answer itself. Without this, a replacement that only wrote a completion would pass. |
| `record-before-answer`, `after-answer` | Exactly 0 | The completion exists, so nothing is owed. |

All three also require exactly one stored Dispatch answer, no new side-question model request and no conversation line. The count of answer requests must stay the same through each later replacement and the final model barrier. `cut-N-manifest.json` keeps every request as `answerAttempts`, and the count after the deletion as `replacementAnswerSends`. A completed answer keeps the same completion id across replacement.

At D, the pre-answer `before-line` side question becomes late on listener redelivery (`consumer-delivery.ts` derives late from delivered count/stored time). The current product persists `passed-over`, asks no model again and posts no answer. Verification v42 defers the one-card requirement on Codex until `c-repeat` holds. The fixture records `deferred-until-c-repeat; no late-card claim`. It does not call this an answered side question and does not claim R10's card is proved.

## Isolation and transfer

The copied state is the entire issue volume `/legion`, not just the transcript or a convenient CodexHost root. The canonical home is `/legion/scratch/state/implementer/codex/<claim>/1`. Daemon-owned `TMPDIR=/legion/scratch/tmp`, cache/data and role state under `/legion` are deliberately retained. Empty ephemeral paths are role HOME `/home/legion`, ordinary `/tmp` and `/run/legion`.

The daemon boundary was previously checked against MAIN `0d96bd3e0125782a022e0cae9ad1ede678e35a84`: `sandbox/names.go` names `/legion` and the issue volume; `sandbox/podkind.go` mounts it and keeps role-homes/role-runtime as separate emptyDirs; `sandbox/manifest.go` places issue tmp/cache/data/state under `/legion`; `sandbox/codex.go` and `runtime/codex.go` derive the claim/home-generation binding. This patch preserves that layout.

`codex-new-pod.sh remove` no longer inventories or rejects a live Unix socket before removal. It captures running-container evidence, force-removes the container, verifies that id is absent, then inventories the volume and rejects any socket that still accepts. `replace` reuses that post-deletion snapshot, copies every entry into a new directory without hardlinks, checks identical path/content/mode inventories and different `(device,inode)` pairs, and creates a different container id from the same immutable image. It recreates dead Unix socket entries rather than silently discarding them. Other special-file types still fail explicitly.

Each replacement has private PID/IPC namespaces and fresh tmpfs HOME, `/tmp` and `/run/legion`. `fresh-before-mkdir.json` proves those three paths empty and no inherited Codex/plugin/tmux processes before fixture initialization. `replacement-isolation.json` records old/new ids, old absence, running state, namespace mode and empty-path inventory. Namespace inode numbers may be reused after deletion, so they are evidence, not an inequality assertion. The image and identical declared read-only checkout/Bun/pinned Codex/plugin/config inputs are independent immutable inputs, not old-container writable state. No old HOME, root filesystem, process namespace or runtime mount is shared.

The hold control and proof event stream are issue-owned. The copied control is recorded before startup. Inside B, the native thread/market are attached, `control.json` is erased before `resume()`, and `before-resume.json` records that erasure and the saved event offset. Parent and stage read events only after the copied stream's saved offset. This prevents a stale hold or old event from qualifying the replacement.

## Genuine controls and current limits

A negative control qualifies only when one typed property check fails. `CutFailure` in `host-records-codex-container-cuts.ts` is that check: an `AssertionError` with a property name, the exact assertion text, and the actual and expected numbers. It is thrown only after the checked deletion of the old container, and for the three properties of a replacement only once the replacement is live. The controller compares the property and the whole message with the selected control. It does not search error text. A timeout, compile failure, missing hook, bad pack, HTTP setup failure or driver fault is another kind of error and gives `failed`. A cleanup error also gives `failed`, whatever was seen before it. A mutation that passes gives `control-not-observed`.

| Control | Product under test | Boundary and kind | Property | What must be seen |
| --- | --- | --- | --- | --- |
| Own rows not read | Held + `own-rows-before-the-start-not-read.patch` | `line-before-record`; direct, topic or person | `conversation-effect-repeated` | 2 or more lines where 1 is due |
| Record dropped | Held, with `--volume-mutation hide-card-drop-record` | `record-before-answer`; direct or topic | `conversation-effect-repeated` | 2 or more lines where 1 is due |
| Record first | Held + `before-line-record-first.patch`, with its manifest | `before-line`; direct | `conversation-effect-lost` | Exactly 0 lines where 1 is due |
| Side question asked again | Held + `side-question-answer-reasked.patch`, with its manifest | `line-before-record` or `record-before-answer`; side question | `side-question-asked-again` | Exactly 1 model request in the replacement where 0 are due |
| Answer before record | Plain + `answer-before-record.patch` | `after-answer`; any one kind | `completion-missing` | Exactly 0 completions on the deleted volume where 1 is due |
| Answer before record | Plain + `answer-before-record.patch` | `after-answer`; any one kind | `answer-before-record` | The completion's line ends after the file size sampled at `done` |

The assertion texts are:

- `conversation-effect-repeated` and `conversation-effect-lost`: `Duplicate or missing conversation effect after replacement`. The two share a text, so a lost line cannot pass for a repeated one, or the reverse: the property and the boundary tell them apart.
- `completion-missing`: `Volume lacked required completion record at deletion`. Two completions, or one that is early, now fail another check.
- `answer-before-record`: `The relay was answered before the completion was in the file`. The sampled file size must be a number. A missing sample is a driver fault and never this property.
- `side-question-asked-again`: `Replacement re-asked side question model`.

`cut-results.json` holds `control` (the selected property and its source binding) and `failedProperty` (the property that failed, its numbers and its witness). When another property than the selected one fails, the status is `failed`, and `failedProperty` still says which one it was.

### The four controls without a manifest

1. **Own rows not read:** the old line is confirmed before deletion. The patched replacement ignores own rows from before its start, so redelivery should show the line again.
2. **Record dropped:** `hide-card-keep-record` is the positive beside it. It removes only the card's embedded ids/marks at unchanged byte lengths and updates recorded row digests, using `CodexHost.hideCard`'s existing algorithm. The words and completion stay, and recovery must keep one line and the same completion id. `hide-card-drop-record` does the same and removes the records that name the publication, from the copied file and not from A's. The pair shows that the stored record suppresses the copy, and not the card's mark. It is a deliberately damaged copied volume, not a normal positive transfer.
3. **Answer before record:** the patch makes the completion append fire-and-forget in both shared runtime paths. This is a race, and the fixture does not delay the writer or add a hold. If the write wins, the result is `control-not-observed`; do not say the product failed. [INFERENCE] The append will usually reach the file before Docker removes the container, so `answer-before-record` is the likelier of the two properties.
4. **No volume:** keep the existing `idle` A/B/absent run once. Its empty-volume arm asks the pinned Codex app-server to resume A's actual native thread and requires a natural missing-thread error naming that id, no retained rollouts and no old records. It proves volume dependence, not ordering at each cut.

For own rows not read and answer before record, the run records only the product SHA. Nothing in the fixture proves that the SHA holds that patch and no other change. Main must compare the mutant's diff with the patch.

### The two controls with a manifest

`codex-container-controls.py` writes one patch and one manifest for each; [its guide](codex-container-controls.md) explains the mutations. `--control-manifest` takes the control's own `CONTROL.manifest.json`, not the index `manifest.json`. The patch must lie beside it.

Before the stack starts, the controller requires all of these:

- The control's name, property, cases, edited files and assertion text are the ones that the orchestrator holds for it.
- The patch file has the manifest's SHA-256.
- The product under test differs from the manifest's held product in the edited files alone, across `packages`, `.codex-pin`, `.bun-version` and `bun.lock`.
- Every file in `source_guards` has the recorded blob in the held product. In the checkout it has the recorded bytes, or for an edited file exactly `afterSHA256`.

So `--product-sha` is the mutant's SHA, and the manifest's `product` is the held product it was made from. Commit the mutant with that held product as its parent, or the runner's clone may not have the held commit. The controller copies the manifest and patch into the evidence directory unchanged, and `source.json` records their hashes and the generator's.

**Record first.** This control alone may have a completion at the `before-line` hold; without its manifest the hold still requires zero. At the hold it requires:

- one completion with the outcome `passed-over`, `shown: false` and the reason `message recorded before its conversation effect`;
- the events `append`, then `after-append` with that completion's id, then the message's first `findRow`, where the host is held;
- no line, owed answer, `done` or `nak`.

The deleted volume must hold that same completion, unchanged, with no line and no `done` or `nak`. After recovery, the new-sequence replay and the redelivery, the replacement must still hold that completion alone. Only then does the zero-line check fail as the control's red. This control catches a record written before the row search. It does not catch one written after the search and before the effect: that needs a later cut, which does not exist.

**Side question asked again.** The old cut keeps all its normal checks: 1 model request, 1 Dispatch answer, 1 owed answer, and 0 completions at `line-before-record` or 1 at `record-before-answer`. Once the replacement is live, resumed on the same thread with the copied hold erased, the controller waits up to 180 seconds for a model request for that question. This comes before the waits for recovery, replay and completion. It reads only the replacement's own `model.jsonl`, so the copied log of the old container does not count, and each request must be later than `rmFinishedAt`. It saves the state as `replacementControl`, and requires exactly 1 request. It does not need a second Dispatch answer.

**Still unproved:** no control has been run. Own rows not read and record dropped do not apply to a side question.

## Exact assembly contract for Main

The existing driver builder and integration script were outside this assignment. Include all five code/image files below at `scripts/e2e/lib/` in the driver's immutable overlay (the `.md` is a handoff artifact, not executable input):

```text
codex-new-pod.sh
codex-container.Dockerfile
host-records-codex-container-stage.ts
host-records-codex-container-orchestrator.ts
host-records-codex-container-cuts.ts
```

The layout, host, installer, relay, model and DispatchGate helpers come from the qualified composed driver; do not replace those with product files from another commit. The new helper's relative imports require it beside the orchestrator.

Existing `driver.sh` picks `host-records*` but Main must add `host-records-codex-container-cuts.ts` to any explicit integration/typecheck input list. Preserve the original idle proof's constructor/layout/QueueWatch/install adaptations. Static qualification must include these three TS files once after all overlays are assembled. No local build/check was run by this worker.

For each product variant `P`, assemble the driver files from the one qualified driver `V` onto P, preserving P's product packages. A temporary Git index avoids editing the user's worktree. The source assembly below is a recipe for Main, not a command run by this worker:

```bash
W=/legion/workspaces/cybermonklabs/legion/infra-8612
T=/legion/scratch/tmp/tester/later
P=FULL_PLAIN_OR_HELD_OR_MUTATED_PRODUCT_SHA
V=FULL_QUALIFIED_DRIVER_SHA
I=$(mktemp "$T/codex-container-index.XXXXXX")
L=$(mktemp "$T/codex-container-files.XXXXXX")
export GIT_INDEX_FILE=$I
rm -f "$I"
git -C "$W" read-tree "$P"
git -C "$W" ls-tree -r "$V" scripts/e2e > "$L"
while read -r mode type blob path; do
  case "$path" in
    scripts/e2e/*host-records*|scripts/e2e/lib/codex-new-pod.sh|scripts/e2e/lib/codex-container.Dockerfile)
      git -C "$W" update-index --add --cacheinfo "$mode,$blob,$path" ;;
  esac
done < "$L"
for name in codex-new-pod.sh codex-container.Dockerfile host-records-codex-container-stage.ts host-records-codex-container-orchestrator.ts host-records-codex-container-cuts.ts; do
  mode=100644; test "$name" != codex-new-pod.sh || mode=100755
  blob=$(git -C "$W" hash-object -w "$T/$name")
  git -C "$W" update-index --add --cacheinfo "$mode,$blob,scripts/e2e/lib/$name"
done
C=$(git -C "$W" commit-tree "$(git -C "$W" write-tree)" -p "$P" -m 'scratch: Codex-only replacement-container cut proof')
printf 'product=%s\ndriver=%s\nfixture=%s\n' "$P" "$V" "$C"
rm -f "$I" "$L"
unset GIT_INDEX_FILE
```

Main already owns the existing held-product assembly (`d-products.sh`) and mutation assemblies. Use them; do not run the held product through `d-extra.sh`, because that script also schedules main-Claude compatibility. Held cuts and held controls need a **separate Codex-only scratch workflow/job**. The plain after-answer run may use that same Codex-only job class, with a plain pack. The existing idle job stays separate and runs once.

## Remote-only commands

All Docker, hosts, packing, Go and TS qualification belong on the parent's GitHub scratch-workflow machines. Nothing below was executed here. Reuse the pinned runner actions, frozen install, contract generation and seven-binary preparation from the current `d-extra.sh` replacement job, but omit its main-Claude job completely for a held product. Main runs the driver build once, not one rebuild per selector. Use the already measured allocation; `2` CPUs/`2g` below match the current remote recipe, not a new measurement.

On each exact product/driver fixture checkout, after its existing dependency, contract and prebuilt-binary preparation:

```bash
mkdir -p "$RUNNER_TEMP/codex-image-context" "$RUNNER_TEMP/container-cache"
docker build --build-arg PROOF_UID="$(id -u)" --build-arg PROOF_GID="$(id -g)" \
  --iidfile "$RUNNER_TEMP/codex-image-id" -f scripts/e2e/lib/codex-container.Dockerfile \
  "$RUNNER_TEMP/codex-image-context"
export HOST_RECORDS_PREBUILT_DIR="$RUNNER_TEMP/bins"
export TMPDIR="$RUNNER_TEMP/container-cache"
# LEGION_TEST_PG_DSN is the existing job's isolated loopback test PostgreSQL URL.
P=FULL_EXACT_PRODUCT_SHA
BOUNDARY=before-line
bun scripts/e2e/lib/host-records-codex-container-orchestrator.ts \
  --product-sha "$P" --boundary "$BOUNDARY" \
  --image "$(cat "$RUNNER_TEMP/codex-image-id")" \
  --helper "$GITHUB_WORKSPACE/scripts/e2e/lib/codex-new-pod.sh" \
  --evidence-dir "$RUNNER_TEMP/codex-container-$BOUNDARY" --cpus 2 --memory 2g
```

Run `before-line`, `line-before-record`, `record-before-answer` on the held product; run `after-answer` on plain product. Each defaults to direct/topic/person/side-question. These are independent invocations with new evidence directories. To retain the baseline once, run without `--boundary`, `--kinds`, `--volume-mutation`, `--expected-failure` or `--control-manifest` on plain product.

Control option additions (each uses its own product checkout/pack and new evidence directory):

```bash
# Held product + historical own-rows-before-the-start-not-read patch:
--boundary line-before-record --kinds direct \
  --expected-failure 'Duplicate or missing conversation effect after replacement'
# Held product; independent kept-record positive:
--boundary record-before-answer --kinds direct --volume-mutation hide-card-keep-record
# Same held product, new invocation and copied volume:
--boundary record-before-answer --kinds direct --volume-mutation hide-card-drop-record \
  --expected-failure 'Duplicate or missing conversation effect after replacement'
# Plain product + historical answer-before-record patch:
--boundary after-answer --kinds direct \
  --expected-failure 'The relay was answered before the completion was in the file'
# Held product + before-line-record-first.patch:
--boundary before-line --kinds direct \
  --control-manifest "$CONTROLS/before-line-record-first.manifest.json" \
  --expected-failure 'Duplicate or missing conversation effect after replacement'
# Held product + side-question-answer-reasked.patch, once for each of the two boundaries:
--boundary line-before-record --kinds side-question \
  --control-manifest "$CONTROLS/side-question-answer-reasked.manifest.json" \
  --expected-failure 'Replacement re-asked side question model'
--boundary record-before-answer --kinds side-question \
  --control-manifest "$CONTROLS/side-question-answer-reasked.manifest.json" \
  --expected-failure 'Replacement re-asked side question model'
```

For the after-answer control, choose one of its two signatures before the run. If the other one occurs, keep the result and classify it from `failedProperty`; do not run again to win the race.

Inspect `main.json`, `cut-results.json`, each `cut-N-manifest.json`, `cut-N-at-hold.json`, `cut-N-copied-before-resume.json`, old `removed.json`/`after-removal-issue.json`, new `fresh-before-mkdir.json`/`transfer.json`/`replacement-isolation.json`, stage `before-resume.json`, model/relay logs, served-by/broker-auth logs and the final native-resume response. Preserve complete evidence privately: fixture input JSON includes the scratch scoped authentication. A green process exit is not sufficient without the exact boundary/count/identity evidence above.

## Unresolved integration and qualification

- Main must choose the final joined plain D SHA and derive its held/mutated products. Current pins above are source context only.
- Main must integrate the changed cut helper and orchestrator and run one serialized static qualification; none was run here.
- `codex-container-workflow.py` was written separately. As read for this version (SHA-256 `dd06c5ea460b47a6cf444bf0521d9cd9d3c80774fdb5aa8387575e560c9568c3`), it has no `--control-manifest`, does not accept the side-question text, and refuses the duplicate-effect text at `before-line`. Neither manifest control can go through it until it does. It copies any committed driver path that matches `scripts/e2e/*host-records*`, so a manifest and patch committed under `scripts/e2e/controls/host-records/` would reach the runner.
- The generator pins the reviewed held product's source. If the final D changes a guarded file, it refuses, and its guards need a new source read.
- The record-first and re-ask controls now have a source path from patch to exact failure, but no observed red. They are not waived.
- R10's late card remains deferred until `c-repeat`; this fixture records that limit explicitly.
- Actual Docker deletion gap, default release behavior, row import, side-question idempotency replay and every control outcome remain runtime observations to collect, not source-proven passes.
