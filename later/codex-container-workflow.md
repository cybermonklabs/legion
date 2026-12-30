# Codex-only replacement-container workflow

The two files are source-only: this worker has not run the launcher, prepared commits, syntax-checked it, built, tested, started hosts or pushed anything.
Main must independently qualify the final bytes and run the final repaired product remotely.
The older `efafa944` plain product and `24c5687e` held derivative are superseded, not acceptance inputs.

`codex-container-workflow.py` prepares one Codex-only job per invocation.
It never invokes main-Claude compatibility, including on held products.
The workflow path is `.github/workflows/tester-schedules.yaml`, which preserves the parent's existing Envoy subscription route.

## Inputs and preparation

Required arguments:

- `--product`: full lowercase 40-character SHA of the final plain, held or mutated product.
- `--driver`: full SHA of the independently qualified driver with the current container helpers.
- `--boundary`: `idle`, `before-line`, `line-before-record`, `record-before-answer` or `after-answer`.
- `--suffix`: a new 6–64-character lowercase letter/digit/hyphen identifier.
- `--raw-recipient`: one public `age1...` X25519 recipient; Main retains its matching private identity outside saved/public trees.

Optional arguments:

- `--kinds direct,topic,person,side-question`: a distinct subset, in chain order; cuts default to all four.
- `--volume-mutation none|hide-card-keep-record|hide-card-drop-record`.
- `--expected-failure`: one exact assertion below.
- `--control-manifest PATH`: the generated per-control manifest, with its adjacent named patch.
- `--repo PATH`: local object store/checkout; defaults to the current directory.
- `--output-dir PATH`: new preparation directory; defaults to `codex-container-run-SUFFIX` beside the launcher.
- `--prepare-only`: always enabled, including when omitted; no automatic push exists.
- `--qualification-only`: permits known old inputs for preparation smoke only, disables the entire generated job with `if: ${{ false }}`, and emits no push command.

Exact assertion values:

```text
Duplicate or missing conversation effect after replacement
Volume lacked required completion record at deletion
The relay was answered before the completion was in the file
Replacement re-asked side question model
```

Idle refuses all cut-only options.
A negative control selects one kind.
A copied-volume mutation selects one `direct` or `topic` kind at `record-before-answer`.
The kept-record arm is a positive; dropped-record requires its exact duplicate-effect negative assertion.
Record-first at `before-line`/`direct` requires its matching manifest.
The re-ask signature requires its matching manifest and `side-question` at either `line-before-record` or `record-before-answer`.
No global string match can select either manifest-only control.

Preparation uses Git plumbing, a separate temporary index and disabled lazy fetch.
It performs no network, push, dependency install, plugin pack, build, test or host run.
Missing objects fail rather than trigger a fetch.
The user's worktree, index, refs and production packages are unchanged.
Fixture and workflow commits remain unreachable until Main executes the printed push command; retain their receipt until then.

Known withdrawn/superseded product inputs are refused unless `--qualification-only` is present:

```text
dec5ec719e74cee2dbc16d58b82b62f3326f426a
9b8f8ab8d255a1d9dadb06c56495328647d7953a
d1d5492c11b52fb200b1bd7d100c5d04a46c37f2
efafa944cb8d90c4b6383408c1a90fd0cd6e53ed
24c5687e854abfcb4efca613e56efff6f5ac2b44
```

A manifest bound to one of those held inputs is also qualification-only.
This denylist does not establish that an arbitrary other SHA is final: Main supplies the announced final repaired input and checks any older control mutant's diff independently.

## Immutable assembly and control binding

The qualified driver must already contain these files under `scripts/e2e/lib/`:

```text
codex-new-pod.sh
codex-container.Dockerfile
host-records-codex-container-stage.ts
host-records-codex-container-orchestrator.ts
host-records-codex-container-cuts.ts
host-records-codex-layout.ts
host-records-codex-host.ts
host-records-stack.sh
```

The launcher copies only committed `scripts/e2e/*host-records*` proof/runtime paths plus the transport/Dockerfile from that driver onto the selected product.
It removes proof-only paths absent from that driver from the private index.
It does not read live scratch fixture files or overlay production packages.
The parent must integrate and qualify the current repaired stage, orchestrator, cuts, transport and Dockerfile before providing `--driver`.

For a manifest control, the launcher reads the manifest and adjacent patch once, checks the known name/property/cases/edited paths/assertion, and verifies the patch's SHA256/byte count.
It copies the exact bytes into:

```text
scripts/e2e/controls/host-records/CONTROL/CONTROL.manifest.json
scripts/e2e/controls/host-records/CONTROL/CONTROL.patch
```

The orchestrator receives that committed manifest path, never the original private scratch path.
The receipt records the committed paths, manifest/patch/generator SHA256 and held product SHA.
The held product must be an ancestor of the mutant so the runner's full-history checkout contains it.
Commit the mutant on top of its held input.

The repaired orchestrator remains authoritative for `readControl`/`selectCutControl`, exact source guards, mutant-vs-held edited-file equality, package/pin equality and packed hook compatibility.
The first three cuts require a held pack; `after-answer` requires a plain pack.
The idle job refuses the proof variable in product source, and evidence collection checks the packed flag for an exit-zero proof.
No pack or orchestrator runs during preparation, so preparation is not hook qualification.

`receipt.json` binds product/driver, selected tuple, qualified overlay blob/SHA256 values, product package/tool manifests, public recipient, launcher SHA256, fixture/tree SHA, workflow/tree/blob/SHA256 and exact push command.
The embedded receipt omits circular resulting hashes; the external receipt adds them.
The actual remote source hash record includes `orchestratorSHA256` as well as transport/stage/cuts hashes.

## One existing job route

The generated job reuses the checkout, local Bun setup, Go setup and artifact action pins from `d-extra.sh`.
It preserves `ubuntu-24.04`, the 90-minute safety timeout, frozen Bun install, contracts generation and the same seven prebuilt Go binaries.
It preserves isolated loopback PostgreSQL with the existing immutable CI image and `--cpus 2 --memory 2g --shm-size 1g`.
The Codex containers keep `--cpus 2 --memory 2g` and one immutable image built from the qualified Dockerfile.
There is one orchestrator invocation, not a matrix, second installer, custom Job runner or Claude compatibility job.
Idle retains the existing A/B/absent-volume proof once; each cut uses the existing sequential container chain.

## Ciphertext-only proof transport

The added encryption tool is the standard Ubuntu Noble package `age=1.1.1-1ubuntu0.24.04.3`, listed by the [Ubuntu package record](https://packages.ubuntu.com/noble/age).
Authenticated package installation pins that exact version; failure has no unpinned fallback.
The workflow records the installed package version and binary SHA256, and validates the supplied public recipient before the proof.
The launcher never generates, reads or stores a private identity.
Do not put one in any checkout, receipt, workflow or artifact.

Controller stdout/stderr stay under a private runner directory and are not printed to the public job log.
The `always()` evidence step streams the existing bounded tar directly into `age --encrypt` without a plaintext tarball.
It retains the existing exclusions for stack binaries, downloaded CLI binary/npm home and copied issue cache.
All remaining raw proof—including scoped auth/config, manifests, model/relay logs, controller output, `source.json`, `main.json`, `cut-results.json`, `control`, `failedProperty`, cut holds/recovery and isolation witnesses—stays inside ciphertext.
No public per-file digests, process classifications, sanitized payloads or projected outcome trees are produced.

Only three exact paths are uploaded with the existing seven-day retention:

```text
source-binding.json
transport.json
raw-evidence.tar.gz.age
```

`source-binding.json` holds immutable input/output commit and source hashes, the input receipt, and control bindings only.
`transport.json` holds controller exit, required-witness presence/binding problems, archive exclusions, tar/age exits and ciphertext SHA256/size.
It never calls encryption or artifact upload a product pass.
Full qualification is explicitly incomplete until Main decrypts and reviews the raw proof.

Collection requires actual nonempty regular JSON controller/source/main witnesses, rejects symlinks in their path, and requires `cut-results.json` for any cut.
It binds actual fixture/product/helper/stage/cuts/orchestrator hashes to the input receipt.
A manifest run additionally binds the unchanged evidence manifest/patch hashes and actual source control hashes.
If controller exit is zero, it also requires the boundary's hold, live-stage, deletion, replacement and final-result witnesses, as applicable to the selected positive/negative path.
A nonzero controller exit always marks the required set incomplete; `complete: true` or `verdict: "pass"` in `main.json` also records controller/main disagreement.
An empty run, absent/malformed/symlink witness or wrong hash cannot report the required set complete.
This is a presence/binding check, not a second product oracle.

Collection still attempts encryption when proof witnesses are missing or the controller failed, preserving diagnosis.
Transport success and witness completeness remain separate fields.
A failed required set or nonzero tar exit makes collection fail even if encryption succeeds.
Tar exit 1 retains the encrypted archive for diagnosis and records that the input changed during archiving; it never qualifies a proof.
Encryption failure or a fatal tar exit removes partial ciphertext and fails collection.
No plaintext fallback upload exists.

## Exact preparation commands

Supply final immutable inputs; no historical default is embedded:

```bash
W=/absolute/path/to/qualified/checkout
T=/legion/scratch/tmp/tester/later
L=$T/codex-container-workflow.py
: "${PLAIN:?full final plain product SHA}"
: "${HELD:?full final held product SHA}"
: "${DRIVER:?full qualified driver SHA with repaired container helpers}"
: "${RAW_RECIPIENT:?public age1 recipient; matching identity retained privately}"
: "${RUN_TAG:?fresh lowercase/digit/hyphen run identifier}"
```

Prepare the plain idle baseline once, three held boundaries and plain after-answer independently:

```bash
python3 "$L" --repo "$W" --product "$PLAIN" --driver "$DRIVER" \
  --boundary idle --suffix "$RUN_TAG-idle" --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$HELD" --driver "$DRIVER" \
  --boundary before-line --suffix "$RUN_TAG-before-line" --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$HELD" --driver "$DRIVER" \
  --boundary line-before-record --suffix "$RUN_TAG-line-record" --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$HELD" --driver "$DRIVER" \
  --boundary record-before-answer --suffix "$RUN_TAG-record-answer" --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$PLAIN" --driver "$DRIVER" \
  --boundary after-answer --suffix "$RUN_TAG-after-answer" --raw-recipient "$RAW_RECIPIENT" --prepare-only
```

The existing source-bound mutation assembly supplies the following independent mutants and manifests; this launcher applies no mutation:

```bash
: "${OWN_ROWS_MUTANT:?held plus existing own-rows-before-the-start-not-read patch}"
: "${ANSWER_FIRST_MUTANT:?plain plus existing answer-before-record patch}"
: "${RECORD_FIRST_MUTANT:?held plus generated before-line-record-first patch}"
: "${REASK_MUTANT:?held plus generated side-question-answer-reasked patch}"
: "${CONTROL_DIR:?directory holding generated per-control manifests and adjacent patches}"
```

Exact independent control preparations:

```bash
python3 "$L" --repo "$W" --product "$OWN_ROWS_MUTANT" --driver "$DRIVER" \
  --boundary line-before-record --kinds direct --suffix "$RUN_TAG-own-rows" \
  --expected-failure 'Duplicate or missing conversation effect after replacement' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only

python3 "$L" --repo "$W" --product "$HELD" --driver "$DRIVER" \
  --boundary record-before-answer --kinds direct --volume-mutation hide-card-keep-record \
  --suffix "$RUN_TAG-keep-record" --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$HELD" --driver "$DRIVER" \
  --boundary record-before-answer --kinds direct --volume-mutation hide-card-drop-record \
  --expected-failure 'Duplicate or missing conversation effect after replacement' \
  --suffix "$RUN_TAG-drop-record" --raw-recipient "$RAW_RECIPIENT" --prepare-only

python3 "$L" --repo "$W" --product "$ANSWER_FIRST_MUTANT" --driver "$DRIVER" \
  --boundary after-answer --kinds direct --suffix "$RUN_TAG-answer-first" \
  --expected-failure 'Volume lacked required completion record at deletion' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$ANSWER_FIRST_MUTANT" --driver "$DRIVER" \
  --boundary after-answer --kinds side-question --suffix "$RUN_TAG-side-answer-first" \
  --expected-failure 'The relay was answered before the completion was in the file' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only

python3 "$L" --repo "$W" --product "$RECORD_FIRST_MUTANT" --driver "$DRIVER" \
  --boundary before-line --kinds direct --suffix "$RUN_TAG-record-first" \
  --control-manifest "$CONTROL_DIR/before-line-record-first.manifest.json" \
  --expected-failure 'Duplicate or missing conversation effect after replacement' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only

python3 "$L" --repo "$W" --product "$REASK_MUTANT" --driver "$DRIVER" \
  --boundary line-before-record --kinds side-question --suffix "$RUN_TAG-reask-line" \
  --control-manifest "$CONTROL_DIR/side-question-answer-reasked.manifest.json" \
  --expected-failure 'Replacement re-asked side question model' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only
python3 "$L" --repo "$W" --product "$REASK_MUTANT" --driver "$DRIVER" \
  --boundary record-before-answer --kinds side-question --suffix "$RUN_TAG-reask-record" \
  --control-manifest "$CONTROL_DIR/side-question-answer-reasked.manifest.json" \
  --expected-failure 'Replacement re-asked side question model' \
  --raw-recipient "$RAW_RECIPIENT" --prepare-only
```

Use fresh independent `--kinds topic` kept/dropped invocations for topic record controls.
Select one after-answer signature before each invocation.
If the other property fails, preserve its exact typed `failedProperty`; do not rerun merely to win the race.
A timeout, build/setup error, absent hook, wrong property or cleanup fault never qualifies as the selected negative control.
A mutant that passes is `control-not-observed`.

For Main's old-head preparation smoke only, add `--qualification-only` to a prepare command with known available immutable inputs.
That receipt has `pushCommand: null` and the whole job disabled, including setup and `always()` steps.
Never count or push that disabled workflow as final proof.

## Launch and private review

Each normal preparation prints the exact push command last and stores it as `pushCommand` in its external receipt.
The empty expected branch lease refuses a remote suffix that already exists.
Main reviews the workflow and input bindings, then executes that exact command to start one job.
The launcher does not execute it.
Main serializes actual hosts and waits on its existing Envoy subscription; no poll/watch command is supplied.

After downloading the artifact through Main's existing route, compare ciphertext SHA256 with `transport.json` and decrypt only into a private issue scratch directory:

```bash
: "${AGE_IDENTITY:?absolute path to matching privately retained identity}"
: "${ARTIFACT_DIR:?downloaded artifact directory}"
: "${PRIVATE_OUTPUT:?new private directory outside checkout/public artifacts}"
umask 077
mkdir -m 700 "$PRIVATE_OUTPUT"
age --decrypt --identity "$AGE_IDENTITY" \
  "$ARTIFACT_DIR/raw-evidence.tar.gz.age" > "$PRIVATE_OUTPUT/raw-evidence.tar.gz"
```

No decrypted archive/file is a public artifact.
Review actual raw source/install hashes; `main.json`; `cut-results.json` with typed `control` and `failedProperty`; manifests and held counts; own-thread/model/Dispatch key/body evidence; relay file-byte ordering; removal timing; whole-volume transfer; fresh ephemeral paths; inherited-control erasure; and native resume responses.
The public-key recipient check does not prove that Main holds a working private key; only actual decryption does.

## Remaining qualification

Main must syntax-check these final bytes, run one narrow prepare-only with known immutable inputs, inspect immutable commits/workflow and product-package equality, then run final-head proofs remotely.
This worker did none of those checks.
No runtime/speed improvement is claimed; timeout, runner, resource bounds and build route remain unchanged.

The [fixture guide](codex-new-pod.md) and [control guide](codex-container-controls.md) define the exact proof and causal typed failures.
Both new manifest controls are source-defined but still need actual runtime observations on final D.
The own-row/card controls do not establish side-question behavior.
R10's late card remains deferred until `c-repeat`; the before-line positive records its existing passed-over outcome.
The record-first control covers persistence before the first row search, not every later record-before-effect placement.
The plain after-answer fault remains an inherently inconclusive race when the write wins.
Deletion delay is measured evidence, not an instantaneous-cut claim.
Encryption, file presence and a green workflow do not remove any of those limits.
