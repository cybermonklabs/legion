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
installed=$(bash .github/actions/install-strace/install.sh "$HOME/.cache/legion/prepush-strace") &&
export "${installed%%$'\n'*}"
```

The installer prints exactly `LEGION_PREPUSH_STRACE=<absolute-path>` and `LEGION_PREPUSH_STRACE_SHA256=<digest>` on stdout.
Download and build logs go to stderr.
It reuses an installation only when `install-identity.json` matches the current inputs, platform and actual binary SHA-256.
It refuses to replace a nonempty destination without an identity file.
`install.sh --check <dest-dir>` verifies an existing installation without building.
`install.sh --identity` prints the platform and inputs hashes used by the hosted cache key.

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

[The source manifest](../../.github/actions/install-strace/source.json) pins Ubuntu's original strace 6.8 archive from Launchpad by URL, exact size and SHA-256.
Its `patches` list pins [the C-only backport](../../.github/actions/install-strace/next-event.patch) of [the upstream `next_event` correction](https://github.com/strace/strace/commit/3a4f0c7c3969ec6e25e729ed6b36a0391764a375) by SHA-256.
Only `EINVAL` identifies a group stop.
`ESRCH` selects `TE_NEXT` so strace waits for the next event instead of issuing `PTRACE_LISTEN` for the stale stop.
Other errors fail with the upstream diagnostic.
No upstream build-system or regression-test changes are imported.

The checked-in [installer](../../.github/actions/install-strace/install.sh) verifies the archive before extraction, applies each listed patch with zero fuzz, builds without debug info so the binary does not depend on its build directory, and publishes the complete installation by a same-parent staging rename.
The identity records the source manifest, installer SHA-256, combined inputs hash, platform and resulting binary SHA-256 (`platform_fields` and `identity` in [the installer](../../.github/actions/install-strace/install.sh)).
Version `6.8` alone never identifies the corrected binary.

Bazel builds `//bazel/tools:prepush_strace` with pinned Make and Zig on both x86-64 and Arm64.
The Arm64 compiler target is `aarch64-linux-gnu`, without a glibc version suffix.
Bazel's [source manifest](../../bazel/tools/prepush-strace/source.json) pins the additional compiler compatibility patches.

## Hosted CI

The [`install-strace` action](../../.github/actions/install-strace/action.yml) restores only the exact `prepush-strace-<os>-<arch>-<platform-hash>-<inputs-hash>` key.
There are no broad restore keys.
A miss builds from source, including on a pull request, in a merge group or in a train before main has filled the new key.
A hit must pass the installer's identity check.
Only main's [`ci-caches.yaml`](../../.github/workflows/ci-caches.yaml) fill saves entries.
A runner image rollout changes the platform identity, so each new image builds from source until main fills its key.
Launchpad is the single archive source, following the verified Ubuntu-download pattern of `install-zsh` rather than a CI-tool release-asset row.

Each nonempty `test-x86_64` leg of `.github/workflows/ci.yaml` installs the recorder before `setup-bazel` and puts its `bin` directory first on `PATH`.
The runtime-input census therefore hashes the same fixed binary and its resolved libraries into `LEGION_RUNNER_TOOLS` that `LEGION_PREPUSH_STRACE` names (the "Install the prepush strace recorder" step and comment in [`ci.yaml`](../../.github/workflows/ci.yaml), the [`install-strace` action](../../.github/actions/install-strace/action.yml), and the [`setup-bazel` action](../../.github/actions/setup-bazel/action.yml)).
The `test-arm64` and `test-browser` legs do not install it.
