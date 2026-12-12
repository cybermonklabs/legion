# Isolated hosted ARM64 Claude Envoy diagnostic

This package prepares a manual-only diagnostic branch, not a merge candidate.
No command, syntax check, hash calculation, build, test, install, network request, VCS operation, push, PR write, or workflow dispatch was run by its author.
Only files under `/legion/scratch/tmp/infra6679-claude-ci-diag` were written.
The repository checkout and the reviewed `claude-diag625-v2` foundation were read, not changed.
Parent checks and independent review remain required before any push or dispatch.

## Package files

| Package path | Installed path on the diagnostic branch |
| --- | --- |
| `workflow/ci.yaml` | `.github/workflows/ci.yaml` |
| `scripts/probe.py` | `.github/claude-diag/probe.py` |
| `scripts/patch_source.py` | `.github/claude-diag/patch_source.py` |
| `scripts/observe.sh` | `.github/claude-diag/observe.sh` |
| `scripts/bun-observer.cjs` | `.github/claude-diag/bun-observer.cjs` |
| `check.py` | `.github/claude-diag/check.py` |
| `INSPECT.md` | `.github/claude-diag/INSPECT.md` |

`check.py` operates on this package layout, not the installed layout.
It can compare all seven installed branch files to this package with `--branch`.
Its optional generated `MANIFEST.sha256` is not a source file and does not hash itself.

## Source identity and checkout separation

The tested commit must be `1cbd1d4e5157dadc3427456e88a1996927c314d4`.
Its full tree is `37a0f93d4477c96b32a527c8af257eff988a1c34`.
Its parents, in order, are `33d76c4f6635b54ce296023b2296a7267b70de1a` and `bbc4b6f5aba45204b754f5abe950bae8e42deb00`.
A PR head with an equal tree is not an acceptable replacement commit.

The diagnostic branch is based on that exact synthetic commit.
Only its `.github/workflows/ci.yaml` and `.github/claude-diag/` differ.
The branch checkout holds the workflow, instrumentation scripts, and the unchanged prerequisite actions.
A separate checkout at `$RUNNER_TEMP/diag-src` holds the original tested source.
The workflow verifies the exact source SHA, full tree, and clean worktree before prerequisites run.
It also fetches the branch commit **locally** into the source object store and checks that every branch file outside the two allowed diagnostic paths still equals the original source.
This matters because local composite actions run from `GITHUB_WORKSPACE`, not from `diag-src`.
That local fetch does not check out the branch over the source.

Before instrumentation, `patch_source.py` independently verifies the exact SHA, full tree, parents, clean tracked/untracked/ignored status, guarded input bytes, pins, preloads, and unique patch anchors.
Only these three source paths change:

- `bazel/bun/runner.sh`
- `packages/claude-envoy/BUILD.bazel` (`_BUILT` shell body only)
- `packages/claude-envoy/scripts/verify-build.sh`

The patcher saves original bytes and SHA-256 values before its first source write.
After the supervisor stops its owned workload, reversal accepts only original or exactly instrumented bytes, checks backups, restores each file, compares it to the original Git blob, and requires the **entire source worktree** to be clean again.
An intervening edit is reported, never deleted or overwritten.
Bazel state, logs, and scripts live outside `diag-src`.

### Synthetic commit fetch caveat

The inspected `.github/workflows/ci-job-claude-envoy.yaml` uses pinned `actions/checkout` without an explicit `ref`; it does not establish a method for retrieving an old synthetic commit.
The reviewed `claude-diag625-v2/probe.py` explicitly uses:

```text
git fetch --no-tags --depth=1 origin 1cbd1d4e5157dadc3427456e88a1996927c314d4
git -c advice.detachedHead=false checkout --detach 1cbd1d4e5157dadc3427456e88a1996927c314d4
```

The hosted workflow retains that exact-SHA method, with `git -C "$RUNNER_TEMP/diag-src"`.
Its success against GitHub was **not exercised** here.
No supplied source proves that `refs/pull/6523/merge` is required or still names this commit.
That merge ref can change; the workflow therefore has no moving-ref fallback, no PR-head fallback, and no automatic retry.
An unavailable SHA stops setup before Bazel and preserves the fetch log for upload.
If a future operator investigates a merge ref, its resolved full SHA must still equal the exact synthetic SHA; an equal tree alone is insufficient.
Any change to retrieval needs another exact-head review before using the one diagnostic attempt.

## Parent offline checks

Prerequisites: existing Python >= 3.11, PyYAML, Git, Bash, Node, and a separate existing local Git checkout whose object store already contains the exact synthetic commit.
The checker installs nothing and performs no network operation.
Set `SOURCE` to that local checkout; do not use a remote URL.
It need not be checked out at the synthetic commit and may have unrelated edits: the checker only reads its Git objects.

The checker compiles Python in memory, parses YAML with duplicate-key rejection and correct handling of `on`, runs `bash -n` on the observer, workflow shell steps and instrumented shell bodies, and runs `node --check` on the Bun preload.
It checks the manual trigger, one ARM64 job, branch guard, original prerequisite order/image, read-only permissions, cache opt-outs, whole target, unmodified row guards/preloads, and absolute budget constants.
In a temporary local shared clone under this package, it exercises apply, intervening-edit refusal, partially applied patch reversal, byte hashes, and clean-tree restoration.
It does not execute workload commands or Bazel.
Only its own temporary directory is removed.

Run these commands from the package directory after setting the local source path:

```bash
export PACKAGE=/legion/scratch/tmp/infra6679-claude-ci-diag
export SOURCE=/absolute/path/to/existing/local/source-checkout
cd "$PACKAGE" && python3 check.py --source "$SOURCE" --manifest "$PACKAGE/MANIFEST.sha256"
cd "$PACKAGE" && sha256sum --check MANIFEST.sha256
cd "$PACKAGE" && sha256sum workflow/ci.yaml scripts/probe.py scripts/patch_source.py scripts/observe.sh scripts/bun-observer.cjs check.py INSPECT.md
```

The first command prints `PASS: ...` on stderr and the seven manifest rows on stdout only after every check succeeds.
A missing synthetic Git object or dependency fails; the checker does not download a substitute.
The commands above have not been run by this worker, so this package includes no asserted digest values or claimed check results.

## Exact local branch assembly — parent only

These commands are instructions, not operations already performed.
They create the branch only in a new local clone under the package directory.
They neither change the primary workspace nor push or create a PR.
`SOURCE`, defined above, is used only as a read-only local object source.
Do not reuse a pre-existing `branch` directory.

```bash
export DIAG_BRANCH=diag/claude-envoy-arm64-infra6679
export DIAG_BRANCH_ROOT="$PACKAGE/branch"
git clone --shared --no-checkout -- "$SOURCE" "$DIAG_BRANCH_ROOT"
git -C "$DIAG_BRANCH_ROOT" switch --create "$DIAG_BRANCH" 1cbd1d4e5157dadc3427456e88a1996927c314d4
git -C "$DIAG_BRANCH_ROOT" remote set-url origin https://github.com/cybermonklabs/legion.git
mkdir -p "$DIAG_BRANCH_ROOT/.github/claude-diag"
cp "$PACKAGE/workflow/ci.yaml" "$DIAG_BRANCH_ROOT/.github/workflows/ci.yaml"
cp "$PACKAGE/scripts/probe.py" "$PACKAGE/scripts/patch_source.py" "$PACKAGE/scripts/observe.sh" "$PACKAGE/scripts/bun-observer.cjs" "$PACKAGE/check.py" "$PACKAGE/INSPECT.md" "$DIAG_BRANCH_ROOT/.github/claude-diag/"
cd "$PACKAGE" && python3 check.py --source "$SOURCE" --branch "$DIAG_BRANCH_ROOT" --manifest "$PACKAGE/MANIFEST.sha256"
cd "$PACKAGE" && sha256sum --check MANIFEST.sha256
```

The parent owns any subsequent local commit and push.
No commit or push command is embedded here.
Before any push, review the exact committed branch head independently and record its full SHA with the package manifest.
Compare the installed files with `--branch` again after the parent commits; an edit after review invalidates that review.
Verify that the complete committed diff from the synthetic commit changes only `.github/workflows/ci.yaml` and `.github/claude-diag/`.
Do not merge this branch, open a PR for it, modify required checks or rulesets, or edit normal PR/merge-group workflows.

Useful read-only commands for exact-head review:

```bash
git -C "$DIAG_BRANCH_ROOT" rev-parse HEAD
git -C "$DIAG_BRANCH_ROOT" status --porcelain=v1 --untracked-files=all
git -C "$DIAG_BRANCH_ROOT" diff --stat 1cbd1d4e5157dadc3427456e88a1996927c314d4 HEAD
git -C "$DIAG_BRANCH_ROOT" diff 1cbd1d4e5157dadc3427456e88a1996927c314d4 HEAD -- .github/workflows/ci.yaml .github/claude-diag
cd "$PACKAGE" && python3 check.py --source "$SOURCE" --branch "$DIAG_BRANCH_ROOT"
```

## Independent review checklist

- The package manifest and all seven installed files match the exact reviewed branch head.
- The diagnostic branch is based on the exact synthetic commit; no product or prerequisite action changed.
- `.github/workflows/ci.yaml` has `workflow_dispatch` as its **only** trigger; no `pull_request`, `merge_group`, `push`, `schedule`, or `workflow_call` trigger exists.
- There is exactly one job, guarded to `refs/heads/diag/claude-envoy-arm64-infra6679`, on `ubuntu-24.04-arm`, with `timeout-minutes: 12`.
- Permissions are only `contents: read`. There is no OIDC write grant, cache-writer role, cache secret, service credential, cache-save action, or changed repository rule.
- All six original prerequisite actions run in order: `setup-bun`, `install-claude-code`, `install-codex`, `pull-test-images`, `install-zsh`, `setup-bazel`.
- The NATS image remains digest-pinned. The original pins remain Bun `1.4.4`, Claude Code `2.1.311`, Codex `0.171.0` with its original integrity, and Bazel `8.9.0`.
- The workflow verifies source identity and every non-diagnostic branch byte before any prerequisite action runs. Tested source and diagnostic scripts stay in separate directories.
- The Bazel command uses the runner's `setup-bazel` binary after **bare** `bazel --version` prints exactly `bazel 8.9.0`; no builds-route bootstrap, profile, store, or preparation helper remains.
- The command runs the whole `//packages/claude-envoy:bun_test`, with `LEGION_E2E=1`, no `mod.test.ts` argument, and no test filter. Original `150000 ms`, row-deadline, both bunfig preloads, `_BUILT`, `--store-in-copy`, and JUnit behavior remain; only the observer preload is added.
- Fail-open markers, ownership-miss handling, pidfd-held incarnation signalling, subreaper adoption, orphan reaping, ancestry checks, and argv/base64 redaction remain.
- All three reviewed polish fixes remain: observer faults alone do not alter raw workload success/failure; `bazel_started` is recorded and set only after successful `Popen`; the Bazel version check uses bare `--version`.
- Shutdown snapshots, source reversal, full-tree cleanliness, result output, and the separately pinned `if: always()` artifact upload have time reserved before the 720s cap.
- Runner facts describe this diagnostic runner only. No resource value is attributed to the original job without original-run evidence.
- The diagnostic is one attempt, not a CI retry, merge check, performance fix, or proof of cause.

## Budget, caches, and interpretation limits

The workflow starts its clock in the first job step, before checkout and prerequisites.
Each of the nine pre-probe steps has a one-minute limit, including checkout, synthetic source setup, and the six original prerequisite actions.
The probe uses an **absolute first-step epoch**, not a fresh 600s allowance after installs.
It stops workload execution by approximately epoch + 600s, reserves through epoch + 630s for pidfd-owned shutdown, post-shutdown snapshots, source reversal and result output, and gives artifact upload a one-minute step limit.
An upload starting at epoch + 630s and using its full 60s allowance ends at epoch + 690s, leaving a nominal 30s before the unchanged 720s job cap.
Step scheduling, filesystem stalls, runner loss, explicit cancellation and artifact-service failures cannot be guaranteed away.
`if: always()` ensures upload is attempted after ordinary prior-step failures, **not** after a runner is already dead or GitHub has hard-cancelled the job.
Compact `DIAG_STAGE`, `DIAG_SNAPSHOT`, and `DIAG_RESULT` lines are flushed directly to job stdout independently of BEP completion.

The setup one-minute limits are diagnostic limits, not claims about the original prerequisites' durations.
A slow install or image pull can stop setup without reaching Bazel; the probe records `setup-incomplete` and starts no workload.
The original actions may contain their own download retries; this package adds no workload or workflow retry.
The whole target may not finish before the shorter observation bound; an interrupted target is not a test failure.
The original job ran other configured targets too; this diagnostic observes the whole named `bun_test` target, not those siblings.

`setup-bazel` receives `restore-cache: 'false'` and `restore-disk-cache: 'false'`, with no cache credentials.
Its inspected action requires no permission beyond `contents: read` for that path.
`setup-bun` disables its tool cache off `main`, and the job refuses every ref except the diagnostic branch.
Bazel uses `--nosystem_rc --nohome_rc --batch`, fresh runner-local repository/disk/output directories, an empty remote cache URL, and remote uploads disabled.
No Actions cache is saved and no shared cache receives instrumented outputs.
The cold caches, disabled cached test results, one attempt, streamed logs, observation preload, and marker/snapshot I/O differ from the original run and can change timing.
A matching hosted runner label and observed `uname -m`, `nproc`, `/proc/meminfo`, `df -h`, and cgroup facts do not prove the original job had the same resources or load.
No CPU, memory or disk number is asserted in advance.

`result.json` separates `bazel_started`, `workload_termination`, `raw_bazel_exit`, and a post-shutdown Bazel exit that must not be misread as a workload failure.
A raw nonzero workload exit remains nonzero regardless of observer faults.
A diagnostic interruption has no raw workload verdict and returns 70.
Observer faults remain evidence but do not by themselves turn a raw zero exit into failure.
Source-reversal/setup errors remain diagnostic failures and must not be reported as a clean run.

Process snapshots redact Authorization headers, Bearer values, URL userinfo, and URL queries before storing text or base64 argv.
The probe removes token/password/secret/credential/API-key/access-key environment names before passing its environment to Bazel.
Raw workload logs, BEP and the compact binary execution log are evidence, **not** a generally redacted export format: test-created stand-in credentials and fixture data can remain.
Do not add live provider credentials or publish raw artifacts without inspecting them.
The source-backup directory contains only the three original public source files.

## One manual dispatch — parent only, after exact-head review and authorized push

Before dispatch, verify that the remote diagnostic branch still resolves to the reviewed full SHA and that `ci.yaml` is available for manual dispatch from the repository's default-branch workflow registration.
This worker did not check workflow-write credentials, default-branch registration, old synthetic-object reachability, hosted runtime capabilities, artifact latency, or network access.
Those are hosted-run prerequisites, not offline-check results.
If a prerequisite is absent, stop; do not modify main to work around it.

This is the only dispatch command:

```bash
gh workflow run ci.yaml --repo cybermonklabs/legion --ref diag/claude-envoy-arm64-infra6679
```

Do not rerun it, request a workflow rerun, push an empty commit, or widen its target selection when it fails.
Read the partial evidence first.

## Evidence retrieval — parent only

Record the dispatched run ID and attempt, then fetch logs and the dedicated artifact into a new directory under this package.
These commands only retrieve evidence; they do not dispatch or rerun anything.

```bash
export RUN_ID=<recorded-run-id>
export ATTEMPT=1
export EVIDENCE="$PACKAGE/evidence-$RUN_ID-$ATTEMPT"
mkdir "$EVIDENCE"
gh run view "$RUN_ID" --repo cybermonklabs/legion --json headSha,event,status,conclusion,jobs,url
gh run view "$RUN_ID" --repo cybermonklabs/legion --log > "$EVIDENCE/job.log"
gh run download "$RUN_ID" --repo cybermonklabs/legion --name "claude-envoy-arm64-diag-$RUN_ID-$ATTEMPT" --dir "$EVIDENCE/artifact"
```

Compare `headSha` to the independently reviewed diagnostic branch SHA, not to the separately tested synthetic SHA.
The artifact's `source-identity.txt`, `source-guard.json`, `invocation.json` and `result.json` bind the tested source.
Inspect, in order:

1. `workflow-context.txt`, source-setup logs, and `result.json` to distinguish setup failure, ordinary Bazel return, diagnostic interruption, and reversal failure.
2. `runtime.json` and `bazel-version.stdout.partial` for observed runner facts and the actual version check.
3. `markers.jsonl`, `incarnations.jsonl`, `processes-*.json`, and flushed job-log summaries for stage boundaries, ownership status, open stages, and kernel-observed Bun exit.
4. Separate runner/Bazel stdout/stderr prefixes and `observer-faults.log`, when present; preserve `.partial` names rather than implying completion.
5. `bep.json.partial` and `execution-log.binpb.zst.partial`, which may be absent or truncated. Missing BEP completion must not discard the independently retained stage/process evidence.
6. `source-reverse.stdout.partial` and `result.json.restoration` for `exact-original-bytes-and-clean-tree` before calling source restoration successful.

If upload fails or the runner is cancelled, retrieve the job log anyway.
A flushed stdout line is an acknowledged observation, not proof that its named snapshot file was uploaded.
Missing evidence stays unknown; it is not a pass, a flake diagnosis, a timeout cause, or authorization for another attempt.
