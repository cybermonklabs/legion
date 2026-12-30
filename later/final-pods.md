# final-pods.sh: parts C and E on real pods

State: the generator now includes driver qualification, source-byte binding and encrypted raw evidence. This version has not had a syntax check or a completed dry run. It has not generated a reviewed workflow, built an image or run a host. No pod result is claimed.

## What it does

`final-pods.sh` overlays the supplied immutable driver on the supplied product commit, then adds a one-purpose workflow on a scratch branch. Without `DRY_RUN=1`, it pushes that workflow commit. It changes no product file outside the driver overlay.

The workflow runs these jobs in order:

1. `qualify`: bind the checked-out driver bytes, bundle the driver, check its strict types and type-checker negative control, then validate every requested pod selector without starting a host.
2. `base-image`, only when `BASE_SHA` is supplied: build the base commit's production worker image using that commit's own Dockerfile, notice action and contract stamp.
3. `pods`: bind the driver bytes again, validate the requested pod selectors with the actual base digest, build the candidate production worker image once, then run each row through `scripts/e2e/host-records-pod-kind.sh`.
4. `required`: run even after failures or skips; pass only if every preceding job succeeded.

`qualify` must succeed before any driver program, host or image build. Each working job installs the pinned `age` package as its first step, before checkout. Each has always-run capture, encryption and upload steps.

The pod driver makes a kind cluster with gVisor, agent-sandbox and external PostgreSQL for each row. It starts, deletes and replaces pods through `kubectl`. One launch takes one matrix. Rows run one after another on one runner.

## Qualification is not pod proof

The embedded qualifier is `remote-qualify.sh`, with SHA-256 `d798856e958050887394c1e042c9283078aa9128d693306165ffe99346902f1d`. The generator refuses another script's bytes. The runner writes those exact bytes and checks that hash before running them.

The qualifier uses the matrix's host and the local selector `handled/after-answer`. It checks bundling, strict driver types, an intentional TS2322 type error and an unchanged source tree. It starts no host. The local selector does not prove pod placement, rollback or either requested row's behavior.

A separate step runs the driver's real `HOST_RECORDS_VALIDATE_ONLY=1` pod entry point for every requested row. It requires exactly one schedule with the expected host, case, name and pod placement. Before the base build, that step uses an explicitly recorded all-zero placeholder digest when a base is needed. The `pods` job repeats it with the actual base-image output. Both records say `hostStarted: false`; neither is a runtime result. Each real row still goes through the driver's own validation.

## Exact sources

The overlay replaces paths under `scripts/e2e` matching `(^|/)host-records[^/]*(/|$)` and these existing helpers:

- `lib/codex-new-pod.sh`
- `lib/codex-container.Dockerfile`
- `lib/main-claude-compatibility.sh`

A matching product driver file absent from the supplied driver is removed. Every other file remains the selected product's file. The generator prints files outside the overlay that differ between the product and driver commits for the parent to judge; it does not copy them.

The committed receipt records the product, driver, base, matrix stem, rows, held operations, public recipient, pinned encryption package, launcher hash, qualifier hash, SHA-256 of every exact driver blob and removed product driver files. The source check in both `qualify` and `pods` recomputes each hash from the checked-out file bytes and rejects changes outside those recorded paths. `binding.json` also records the generated workflow's SHA-256. No scratch path or private identity is embedded in that receipt.

## Before launch

Use a driver with the requested cases in `podCases`. For Pi, its pod runner must compare the numeric release from `.omp-pin` with the executable's version, as `PiHost` already does. For example, `.omp-pin` names `18.18.6-sami.20261226-233647`, while the release reports `omp/18.18.6`. The generator refuses the known old full-pin comparison. The parent composes the one-line driver repair into a new immutable driver; the generator does not edit driver bytes.

For held rows, make the held product as one commit directly on the final product, with the proof patch for that head. The run records `PRODUCT^..PRODUCT`, so a second commit would hide part of the patch. The generator makes or applies no product patch.

- C needs the relevant steps from `pi-host-records-proof.patch` in `packages/pi-envoy`.
- E needs `packages/claude-envoy/src/host-records-proof.ts` and its call sites. In the older set under `review17/controls`, these are in `codex-host-records-proof.patch`, not `claude-mod-host-records-proof.patch`.

The minimum C matrix needs no hold: `handled/answer-behind-a-proxy` and `rollback/new-old-new`. The rollback row needs the base image.

## Syntax review and dry run

The parent runs these commands; this worker has not run them:

```bash
cd /legion/scratch/tmp/tester/later
bash -n final-pods.sh
sed -n "/<<'PY'\$/,/^PY\$/p" final-pods.sh | sed '1d;$d' | python3 -c 'import ast,sys; ast.parse(sys.stdin.read())'
printf '%s\n' handled/answer-behind-a-proxy rollback/new-old-new > c-pod-minimum.txt
DRY_RUN=1 ./final-pods.sh pi "$FINAL_C" "$DRIVER" c-pod-minimum.txt a42a01bc43a6fd2a63a8c226335e6c8e3605a841
```

`DRIVER` must include the Pi pod version-comparison repair. A dry run makes two unreferenced commits in the shared repository and writes `final-pods/<matrix>-<fixture12>/{workflow.yaml,binding.json}`. It does not touch the checkout or its index and does not push. It prints the push command for exactly the prepared workflow commit.

Before pushing, the parent reads the generated workflow and the version fix, parses the YAML and embedded shell/Python, and checks it with the available workflow validator. Source receipt and qualifier heredoc run blocks must contain no GitHub expressions: their embedded source can exceed GitHub's expression-block length limit. Review a base and a no-base workflow, because only the former has a `base-image` job.

## Other launch commands

All revisions are full commit SHAs. `BASE` is `a42a01bc43a6fd2a63a8c226335e6c8e3605a841`.

```bash
./final-pods.sh pi     "$FINAL_C" "$DRIVER" c-pod-plain.txt    -
./final-pods.sh pi     "$HELD_C"  "$DRIVER" c-pod-held.txt     -
./final-pods.sh pi     "$FINAL_C" "$DRIVER" c-pod-rollback.txt "$BASE"

./final-pods.sh claude "$FINAL_E" "$DRIVER" e-pod-plain.txt    -
./final-pods.sh claude "$HELD_E"  "$DRIVER" e-pod-held.txt     -
./final-pods.sh claude "$FINAL_E" "$DRIVER" e-pod-base.txt     "$BASE"
```

Without `DRY_RUN=1`, the script pushes. It needs `python3` and git push rights to `cybermonklabs/legion`.

## Refusals before a commit

The generator refuses:

- any `receipt-time` row, before it reads driver sources;
- qualifier bytes with another SHA-256;
- a row with no pod placement, or whose case `podCases` leaves out;
- a held row without the product proof seam or a required held step;
- a base row without `BASE_SHA`, or a `BASE_SHA` no row uses;
- a base matrix whose product helper no longer uses the expected `crictl pull` call;
- for E, a product that does not pin Claude Code 2.1.311;
- for C, a driver without `OMP_SESSION_EXCLUSIVE=1`, or with the known full-pin version comparison;
- a driver without `taskScope`, or a product missing a package source the driver imports.

## Base image

No release image was found for `a42a01bc`, so the workflow builds it from source after qualification. Its OCI archive and source metadata are intentionally public product artifacts, separate from all raw evidence.

`--base-image` needs an immutable digest. The product helper loads it with `docker exec NODE crictl pull IMAGE`, so the row job serves the OCI image from a registry at `localhost:5001`.

A small `docker` wrapper prepares the node inside that one call: attach the registry to the `kind` network if needed, write the node's `hosts.toml`, then run the pull. Every other Docker call passes through unchanged. A failed preparation fails the row before proof. The generator refuses a base matrix if the product helper no longer has that exact pull call.

The pinned kind node uses containerd 2.3.4 without registry overrides, so it reads `/etc/containerd/certs.d`. This was checked against the image and containerd source, not by running this registry route. The route has not run here. After decryption, its diagnostics are `final-pods/logs/base-registry*.log`.

The base launcher does not know `taskScope`; its plain `json.Unmarshal` frame decoder ignores that field.

## Encrypted evidence

Raw journals, host output, worker/container inspect output, pod records and logs leave the runner only inside `raw-evidence.tar.gz.age`. There is no plaintext fallback or raw directory upload. Public runner output does not dump a row's log; it reports the row, exit, fixed verdict/reason and times. The public step logs also show what the setup and image-build actions print, and the qualifier's own messages about the driver source. Those come from public source, before any host runs.

Encryption uses Ubuntu package `age=1.1.1-1ubuntu0.24.04.3` and public recipient `age1vnhjwfnk4fd5ykhvlnhutnfnte85jj2glkd8x30zthwwh2raza7qp0wvgm`. The private identity remains with the parent tester, outside the source and artifact trees. The runner records the installed package and executable hash in the encrypted payload.

Capture creates both archive roots even when no row directory exists, records step outcomes, stops leftover evidence processes and saves remaining containers' inspect output and logs. Thus an early failure can still produce an encrypted diagnostic record. A failed encryption install does not permit plaintext upload.

Each working job uploads `final-pods-<matrix>-<fixture>-<attempt>-<job>`, kept 14 days, with explicit paths only:

- safe `transport.json`;
- `raw-evidence.tar.gz.age`, only when both tar and age succeed;
- in `qualify` only: the exact qualifier script, pod-selection record, and the qualifier's `qualification.json`, `matrix.txt`, `selections.log`, `bundle.log`, `types.log` and `type-control.log`.

`transport.json` binds the job, matrix, fixture, workflow, product, driver and base. It records tar/age exits and the ciphertext's SHA-256 and size. `rawEncrypted` begins false and becomes true only after successful archive/encryption and ciphertext finalization. On failure, partial output is deleted and no raw bytes are uploaded.

The separate `final-pods-base-<base-sha>` artifact is kept 3 days. Its allowlist is the public base worker OCI archive, source-tree listing, build stamps and image config. Raw captures never enter that directory.

The parent checks the transport's revisions, ciphertext hash and size, then decrypts using its privately held identity into a private directory outside saved trees:

```bash
age --decrypt --identity "$TESTER_RAW_IDENTITY" \
  --output "$PRIVATE_EVIDENCE_DIR/raw-evidence.tar.gz" raw-evidence.tar.gz.age
tar -xzf "$PRIVATE_EVIDENCE_DIR/raw-evidence.tar.gz" -C "$PRIVATE_EVIDENCE_DIR"
```

The decrypted archive contains `final-pods/` and `evidence/`. It excludes per-row `stack/bin` program copies.

| Decrypted path | Content |
| --- | --- |
| `final-pods/binding.txt`, `preparation-receipt.json` | selected revisions, source hashes, workflow/run binding |
| `final-pods/source-tree.txt`, `driver-entries.txt` | tested source entries and driver changes |
| `final-pods/held-product-*.txt` | held product's parent and proof-patch entries, when used |
| `final-pods/image/`, `base/` | image inspect, executable pins, packed plugin digest/seam, base metadata |
| `final-pods/pod-selections.json` | requested rows validated with the actual base digest |
| `final-pods/cases.txt` | each row's exit, verdict, reason and times |
| `final-pods/pods.jsonl` | each captured pod's generation, UID, image and image ID |
| `final-pods/logs/`, `programs.sha256`, `stamps.txt`, `outcomes.txt` | logs, program hashes, stamps and step outcomes |
| `evidence/<row>/` | each row's complete driver evidence, minus program copies |

## Results and limits

A row passes only with exit 0 and `report.json` verdict `pass`. The public reason vocabulary is `passed`, `no-pass-report`, `refused`, `time-limit`, `killed`, `no-report` or `failed`. `verdict=none` means no recognized verdict was read, not a product pass or failure. Exit 124 marks the time limit; exit 137 marks a kill. Read decrypted row logs for the cause. A failed row does not stop subsequent rows; the row job then fails.

Each row has 60 minutes, all rows together 270 minutes, and the pod job 340 minutes. Qualification and source-byte checks are prerequisites, not behavioral proof. Proof still needs the completed real rows, their reports and pod/image/storage evidence, bound to the selected product and driver. Pi through this production-worker pod route, the base-registry route and this rewritten workflow remain unobserved.

## Reused paths and changes

- From `pod18/wf.yaml`: the standard runner, pinned actions and BuildKit image, disk cleanup, prerequisites, driver programs, stamps, worker build arguments, `LEGION_E2E_LOCAL_IMAGE` and `HOST_RECORDS_PREBUILT_DIR`.
- From `scripts/e2e/host-records-pod-kind.sh`: the real row runner, selector-only mode, per-row validation, kind/gVisor/PostgreSQL and pod lifecycle.
- From `pi-old-pod-fence.sh`: driver-file matching/removal, prehost qualification, pinned `age`, transport finalization, ciphertext-only artifact paths and required-job gate.
- From `remote-qualify.sh`: bundle/type checks and the TS2322 negative control, unchanged bytes.
- Added for this route: a separate qualification job, driver hashes compared with checked-out bytes, two pod-selector passes, per-job encrypted capture, the base job and registry wrapper, packed-plugin seam checks and row/pod summaries.
- Unlike the old-pod route, encryption is installed before checkout in every working job. Product behavior, driver bytes, receipt-time exclusion and the driver's own runtime checks are unchanged.
