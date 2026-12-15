# The prepush strace recorder

The leak guard's recording push tests require `LEGION_PREPUSH_STRACE` to name an absolute path to an executable regular file.
They never search `PATH` and never skip for a missing recorder.
Parser-only tests and pushes with recording disabled need no recorder.
Only `//packages/daemon/internal/leakguard:leakguard_prepush_step_test` inherits this variable under Bazel.

## Install locally

Use Linux with native `ptrace` support, Bash 4.2 or later, GCC, glibc's `ldd`, GNU coreutils, GNU make, curl, tar, xz, patch and Python 3.
The installer needs network access to Launchpad.
Build on Ubuntu 24.04, the system of CI's `ubuntu-24.04` runner, whose own strace is this 6.8.
The 6.8 source does not build on Debian 13 (glibc 2.41, gcc 14.2): it stops at `io_uring.c`'s size check of `io_uring_buf_reg` with the system's kernel headers, and at a second `struct sched_attr` with its own bundled ones (`--enable-bundled=yes`).
A gVisor pod cannot run the recorder or the native tests.

From the repository root, choose a dedicated writable directory and run:

```bash
installed=$(bash .github/prepush-strace/install.sh "$HOME/.cache/legion/prepush-strace") &&
export "${installed%%$'\n'*}"
```

The installer prints exactly `LEGION_PREPUSH_STRACE=<absolute-path>` and `LEGION_PREPUSH_STRACE_SHA256=<digest>` on stdout.
Download and build logs go to stderr.
It reuses an installation only when `install-identity.json` matches the current inputs, platform and actual binary SHA-256.
It refuses to replace a nonempty destination without an identity file.
`install.sh --check <dest-dir>` verifies an existing installation without building.

On an x86_64 host with Docker and Ubuntu 24.04's glibc, CI's own recorder can be copied out of its image instead, as [the install-strace action](../../.github/actions/install-strace/action.yml) does.

Run the install/parser smoke:

```bash
go -C packages/daemon test ./internal/leakguard -run '^TestPushStepRecorderRecordsExecs$' -count=1
```

The smoke checks the rig's recorder flags, argv, the `-v` environment print and the exec-output parser with the installed binary.
It does not prove the `ESRCH` correction.
The named push compatibility checks are:

```bash
go -C packages/daemon test ./internal/leakguard -run '^TestPushStepTrustsNoUnlistedDestination$/^jj_git_push$/^a_served_repository_the_role_lists_itself$' -count=1
go -C packages/daemon test ./internal/leakguard -run '^TestPushStepRunsNothingForALocalPush$/^jj_git_push$/^a_push_by_path_to_the_listed_local_repository$' -count=1
```

The recorder variable is a test-process input, not part of a push child's environment.
The hosted causal experiment and its counted series are documented under [`scripts/e2e/`](../../scripts/e2e/README.md).

## Source and build identity

[The source manifest](../../.github/prepush-strace/source.json) pins Ubuntu's original strace 6.8 archive from Launchpad by URL, exact size and SHA-256.
Its `patches` list pins [the C-only backport](../../.github/prepush-strace/next-event.patch) of [the upstream `next_event` correction](https://github.com/strace/strace/commit/3a4f0c7c3969ec6e25e729ed6b36a0391764a375) by SHA-256.
Only `EINVAL` identifies a group stop.
`ESRCH` selects `TE_NEXT` so strace waits for the next event instead of issuing `PTRACE_LISTEN` for the stale stop.
Other errors fail with the upstream diagnostic.
No upstream build-system or regression-test changes are imported.

The checked-in [installer](../../.github/prepush-strace/install.sh) verifies the archive before extraction, applies each listed patch with zero fuzz, builds without debug info so the binary does not depend on its build directory, and publishes the complete installation by a same-parent staging rename.
The identity records the source manifest, installer SHA-256, combined inputs hash, platform and resulting binary SHA-256.
The platform is `uname -s`, `uname -m`, the first GCC and libc version lines, and `ImageOS` and `ImageVersion` where the runner sets them.
Version `6.8` alone never identifies the corrected binary.

## Hosted CI

[The recorder's image](../../.github/prepush-strace/prepush-strace.Dockerfile) runs that installer on Ubuntu 24.04, with its compiler and headers from Ubuntu's archive as it stood at one dated snapshot, and keeps only the installation, under `/prepush-strace`.
A rebuild that changes none of the source, the patch, the build flags or that snapshot therefore makes the same recorder bytes.
`.github/workflows/image-publish.yaml` publishes it, and the `prepush-strace` row of `.github/ci-images.yaml` pins its digest.
Each `test-x86_64` leg of `.github/workflows/ci.yaml` pulls that digest, copies the installation out before `setup-bazel`, and puts its `bin` directory first on `PATH`, so no leg builds strace or reads Launchpad.
The runtime-input census therefore hashes the same fixed binary and its resolved libraries into `LEGION_RUNNER_TOOLS` that `LEGION_PREPUSH_STRACE` names.
The `test-arm64` and `test-browser` legs do not install it.
A change to any file of `.github/prepush-strace` moves the recipe hash that rule 10 of `.github/scripts/check-ci-images.sh` holds the published image to, so the change ships with the digest its own image-publish run pushed.
See [the daemon CI notes](../../.github/ci-notes/ci-job-daemon-go.md#why-the-push-recorder-is-copied-out-of-an-image).
