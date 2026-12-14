# Native ARM64 CPU pair: the prepared method

This page is the method as it was prepared before any run. `README.md` beside it records the setup attempt, the measured run and their results.

## Controlling instruction

The [architect's narrowed method](dispatch://LINUX-3830/comment/b4986fef-cbc7-4719-b684-07591df753a0), confirmed by the parent, supersedes the reversed-order and calibration proposal in the preceding instruction.

Run exactly these four observations, sequentially in one complete native ARM64 pod/allocation:

1. Exact base `bd820770ac4475b2a67483b2efa509722a8e97ec`: delimiter Parse leaf.
2. Exact head `9828ae9e0bdac3e41ee31aaa328295352b876ea6`: delimiter Parse leaf.
3. Exact base: escaped-pipe-table ParseRendering leaf.
4. Exact head: escaped-pipe-table ParseRendering leaf.

There is no reversed pass, calibration, outer retry, whole-package test execution or added test case. Each exact tree is compiled once; its binary is reused for its second selected leaf. Compilation necessarily includes the package's existing test files, but it does not run them.

## Files

- `run.sh`: executable remote entrypoint. Requires the existing runner's `RT_ROOT` and `RT_SECOND_ROOT`, refuses a non-ARM host, creates private tools/caches/home under `/work/tmp`, and execs the driver.
- `pair.py`: executable evidence driver. Checks exact source identities and unchanged harness Git blobs, installs pinned ARM64 crane/LLVM, builds each checkout's own engine bundle and pmdoc test binary, and executes the four exact filters. Captures native exits separately from `go tool test2json` conversion. Asserts that the requested leaf starts exactly once, reaches a terminal event, and produces CPU measurements. Deadline, skip, missing leaf, unexpected test, signal and non-CPU failure cannot be classified as a pass.
- `manifest.json`: UNRUN request, exact commits, source blobs, filters, tool/runtime pins, order and unchanged harness policy.
- `submit.sh`: executable parent staging/submission command. Uploads only `run.sh`, `pair.py`, `manifest.json`; reads their object generations; computes their SHA-256 pins; then execs the supplied existing `legion-remote-test.sh`. It is not a replacement Job runner and creates no Job itself.
- `MANIFEST.sha256`: observed SHA-256 values for the four executable/input source files.
- `report.md`: this unrun handoff.

## Parent checks — NOT RUN

The parent alone runs checks. These commands are small source checks, not performance evidence:

```bash
cd /legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64 && bash -n run.sh submit.sh
```

```bash
cd /legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64 && python3 -c 'import ast,json,pathlib; ast.parse(pathlib.Path("pair.py").read_text()); p=json.loads(pathlib.Path("manifest.json").read_text()); assert len(p["order"]) == 4; assert len(set(map(tuple,p["order"]))) == 4'
```

```bash
cd /legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64 && sha256sum -c MANIFEST.sha256
```

Last output for each: **NOT RUN — parent-only checks**. Do not run `run.sh` locally, even as a smoke check. Wrong-input behavior has not been exercised; the source refuses arguments with exit 64 and non-ARM hosts with exit 64 before running the driver.

## Exact parent submission command

After the parent has reviewed the source, and only when the parent chooses to launch the diagnostic:

```bash
TMPDIR=/legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64 \
CPU_PAIR_BUCKET=theorem-build-io \
bash /legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64/submit.sh
```

The runner's existing owner inference must resolve to the parent's normal valid owner. The helper does not invent an owner or use shared configuration. `CPU_PAIR_PREFIX` may be supplied to choose an unused input prefix; otherwise it is `linux/LINUX-3830/cpu-pair-arm64-<UTC>-<PID>`.

`submit.sh` expands to this existing-runner call, with the three real object generations and hashes substituted automatically:

```bash
bash /legion/scratch/tmp/l3830-impl.GZdSuF/legion-remote-test.sh \
  --ref 9828ae9e0bdac3e41ee31aaa328295352b876ea6 \
  --second-ref bd820770ac4475b2a67483b2efa509722a8e97ec \
  --arch arm64 --namespace builds-linux --project linux \
  --cpus 2 --mem 8Gi --work-disk 30Gi --deadline 7200 --expect-secs 1800 \
  --title 'LINUX-3830 two unresolved CPU leaves, exact base/head native ARM64 pair' \
  --artifacts /work/tmp/cpu-pair-arm64-out \
  --out /legion/scratch/tmp/l3830-impl.GZdSuF/cpu-pair-arm64/cpu-pair-arm64.client.log \
  --input 'run.sh=<PREFIX>/run.sh#<GENERATION>@2c9cc7c8e250339a2c88c3d9f3e808e26dc94625f1386ae6fbaff53e2d594b0a' \
  --input 'pair.py=<PREFIX>/pair.py#<GENERATION>@dd7ca3b245120f92100790a678ebc2dc236920d29c71774529690c32b055b406' \
  --input 'manifest.json=<PREFIX>/manifest.json#<GENERATION>@1529b0b276c855e8e7810dfd000a5714bf9feadea0d230cb4e15ac564ee1c3fb' \
  --sh 'bash "$RT_INPUTS/run.sh"'
```

No generation has been obtained or fabricated. The executable submission command obtains each generation from the upload and records all three exact pins in `submitted-input-pins.tsv` before calling the runner. Shell errexit and final `exec` preserve a failed staging/submission command; no final display changes its exit.

### Staging and output layout

```text
Local cpu-pair-arm64/
  run.sh, pair.py, manifest.json, submit.sh, MANIFEST.sha256, report.md
  submitted-input-pins.tsv                 # created only by parent submission
  cpu-pair-arm64.client.log[.attempts]      # created only by the existing runner

Bucket in/<PREFIX>/
  run.sh, pair.py, manifest.json           # generation + SHA-256 pinned, no transcript

Remote /work/in/
  run.sh, pair.py, manifest.json           # runner verifies every pinned download
Remote /work/src/                         # fresh exact head checkout
Remote /work/second/                      # fresh exact base checkout
Remote /work/tmp/cpu-pair-arm64.XXXXXX/    # tools, caches, binaries, private home/config
Remote /work/tmp/cpu-pair-arm64-out/
  requested-manifest.json, sources.json, toolchain.json, v8-modules.json
  build-environment.json, status.json, summary.json (or setup-failure.json)
  hardware/                              # lscpu text/JSON, kernel, CPU info, cgroup/affinity facts
  tools/                                 # setup stdout/stderr, commands and native exits
  build/                                 # both builds, bundles/binary hashes and module/build info
  runs/                                  # all four raw stdout/stderr, JSONL, commands and observations

Bucket out/legion/<runner-run>/
  pod.log, artifacts.tar.gz               # existing runner's normal outputs
```

Inputs use the runner's ordinary pinned `in/` route, not a custom authenticated downloader. Remove the exact staged source object generations after results, and in any event within seven days of staging.

## Source and hardware boundaries

Current CI run `49211612013`, job `151395144075`, executed synthetic merge `76aed2aae3639c69b08f2f8232e1bf393a23a772`. Its tree equals exact head `9828ae9e`: `bd35191b9b46f9186006f6eb4bda3f1d9dd11c74`. The complete current CI log records native `aarch64`, model `Neoverse-N2` at lines 974–982, not x86.

The predecessor CI executed synthetic merge `cae0fb1b093e95a6316b4c54ba8e687106c09ef0`; a direct GitHub object query established that it and exact base `bd820770` share tree `381573d7a3ecb10132d1936e653ce318dd7196ce`.
Its two missing rows were zero-wait deadline collateral, not CPU measurements.
The prepared run uses the exact base checkout.

Both exact commits record identical Git blobs for `timed_row_test.go`, `counted_work_test.go`, and `linear_test.go`; the observed blob IDs are in `manifest.json`. Both also record identical image/tool manifest blobs. These are source identity observations, not test results.

Label any eventual result **Axion/C4A paired evidence**, never identical-runner evidence or a CI pass. The runner's documented ARM route is native `build-arm-spot`, C4A then N4A; actual `lscpu`, CPU model, kernel, cgroup limits and affinity are captured. Report that actual hardware even if the route falls back. Requested test-container resources are two CPUs and 8Gi memory; actual limits are authoritative. CI's N2 runner differs in hardware, OS/container and execution route. The diagnostic uses direct exact-filter binaries, not CI's whole-leg `go-cpu-exec.py` route.

The ARM runner rejects `--one-shot`; no unsupported flag or new Job runner is added. Ordinary Spot mode can replace a lost pod. Inspect the existing runner's `.attempts` and Job pod history. Only one complete pod/allocation supplies a matched pair. A lost or multiple-pod run is unknown for the once-only protocol; do not combine measurements across allocations or silently rerun the diagnostic.

Setup attempt `20261214T052922Z-9828ae9e0bda-a6f1` (archive SHA-256 `9939cac6e14627bc01b1fd045bd59d51042c990ab2a91d423be4c9cc92ee84d2`, retained under `attempt-20261214T052922Z/`) stopped at toolchain metadata, before any package build or leaf observation: the image's Go root has no prebuilt `test2json`. The collector now builds `cmd/test2json` with the pinned Go, hashes that converter, and resolves `compile` and `link` through `go tool -n`. That attempt holds no CPU value, so the next run is the first measurement of each leaf and tree.

## Toolchain and unchanged measurement policy

- Go `go1.27.3`, Bun `1.4.4`: same binaries for both trees, checked by version and recorded by SHA-256. Their pinned OCI indexes and resolved ARM64 image digests are recorded.
- LLVM `21.1.8` image `sha256:46217caa92dbc7ec59fc2e41f1f30db7ed454105a1859646ae93f2650c715f31`: select `linux/arm64` and its last layer exactly as `.github/actions/install-llvm/action.yml` does. Verify the downloaded layer digest. Extract into private `/work/tmp`, not the action's shared `/tmp/legion-llvm` path.
- Crane `0.22.1` ARM64 archive SHA-256 `898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110`: fetched through the exact checkout's existing `ci-tools.sh` helper. No amd64-only switch-probe helper is used.
- V8 Go module `github.com/tommie/v8go v0.45.0` and native dependency `github.com/tommie/v8go/deps/linux_arm64 v0.0.0-20261205081245-0b015d583a76`: assert equal selected versions with no replacement, retain Go sums and downloaded module ZIP SHA-256, and require equality between trees. Retain each test binary's Go build metadata and dynamic-library list.
- Each tree builds its own engine bundle from its frozen lockfile. No bundle, application source, harness, cache policy or timing bound is patched.
- Existing child `GOMAXPROCS=1`, `withoutSharedReads`, thread-CPU measurement, 2.5 growth bound and conditional `engineCostSamples=3` policy remain unchanged. The driver adds no testwait environment, skip filter or runtime retry.

The unchanged harness logs retained per-size CPU/elapsed values, not every internal sampling attempt. Raw logs retain all surfaced values. Observation records preserve those values and derive consecutive-logged-value ratios. On a failed doubling the harness may have remeasured the preceding size without logging that replacement; its explicit failure ratio is authoritative. The report says this rather than invent hidden trial counts or treating a derived ratio as the harness verdict.

## Interpretation and exits

- Both fail the CPU predicate: the predecessor also fails that predicate **on this hardware**. This does not rule out additional head cost.
- Head fails while base passes: regression signal requiring source/cost investigation; not causal proof by itself.
- Both pass here: the Neoverse-N2 CI failure stays unresolved. This is not proof of runner flakiness, a CI pass or permission to retry CI.
- Base-only CPU failure: report the asymmetry without granting an exact-head CI conclusion.
- Missing leaf, deadline, skip, signal, conversion failure or another assertion: unknown, never a pass.

Each native test exit, signal, exact command, raw stdout/stderr and JSONL conversion exit is retained. The driver continues the four scheduled observations after a CPU failure, then returns the first native nonzero test exit; if every native exit is zero but an observation is invalid, it returns 2. Setup failures preserve their positive native status where available, otherwise 2. A printed summary never replaces a failing status with success.

**Exact-head CI remains the required check.** No prepared source or eventual off-CI measurement proves that check.
