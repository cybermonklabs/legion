# The prepush strace recorder

The leak guard's recording push tests require `LEGION_PREPUSH_STRACE` to name an absolute path to an executable regular file.
They never search `PATH` and never skip for a missing recorder.
Parser-only tests and pushes with recording disabled need no recorder.
Under Bazel, only the `leakguard_prepush_record_*` targets of `//packages/daemon/internal/leakguard` and `//packages/envoy/cmd/envoy:envoy_strace_test` get this variable.
`envoy_strace_test` runs `TestContractReads`, which fails as UNKNOWN where it finds no `strace`, or no network namespace with no route in which `strace` runs; outside Bazel, without the variable, it takes `strace` from `PATH`.
Those targets trace the processes they start, so the machine that runs them must allow `ptrace`.
With `--config=remote` that is an executor (`bazel/remote/README.md`, "The capability contracts"); without it, the machine that runs Bazel.
Where a seccomp filter refuses `ptrace`, strace fails with `PTRACE_TRACEME: Operation not permitted`.

## Install locally

Use Linux with native `ptrace` support, Bash 4.2 or later, GCC, glibc's `ldd`, GNU coreutils, GNU make, curl, tar, xz, patch and Python 3.
The installer needs network access to Launchpad.
Build on Ubuntu 24.04.
The 6.8 source does not build on Debian 13 (glibc 2.41, gcc 14.2): it stops at `io_uring.c`'s size check of `io_uring_buf_reg` with the system's kernel headers, and at a second `struct sched_attr` with its own bundled ones (`--enable-bundled=yes`).
A gVisor pod cannot run the recorder or the native tests.

From the repository root, choose a dedicated writable directory and run:

```bash
installed=$(bash bazel/tools/prepush-strace/install.sh "$HOME/.cache/legion/prepush-strace") &&
export "${installed%%$'\n'*}"
```

The installer prints exactly `LEGION_PREPUSH_STRACE=<absolute-path>` and `LEGION_PREPUSH_STRACE_SHA256=<digest>` on stdout.
Download and build logs go to stderr.
It reuses an installation only when `install-identity.json` matches the current inputs, platform and actual binary SHA-256.
It refuses to replace a nonempty destination without an identity file.
`install.sh --check <dest-dir>` verifies an existing installation without building.
`install.sh --identity` prints the platform and inputs hashes for this build.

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
See [the recorder experiment](../../scripts/e2e/docs/prepush-strace-experiment.md) and its controls.

## Source and build identity

[The source manifest](../../bazel/tools/prepush-strace/source.json) pins Ubuntu's original strace 6.8 archive from Launchpad by URL, exact size and SHA-256.
Its `patches` list pins [the C-only backport](../../bazel/tools/prepush-strace/next-event.patch) of [the upstream `next_event` correction](https://github.com/strace/strace/commit/3a4f0c7c3969ec6e25e729ed6b36a0391764a375) by SHA-256.
Only `EINVAL` identifies a group stop.
`ESRCH` selects `TE_NEXT` so strace waits for the next event instead of issuing `PTRACE_LISTEN` for the stale stop.
Other errors fail with the upstream diagnostic.
No upstream build-system or regression-test changes are imported.

The checked-in [installer](../../bazel/tools/prepush-strace/install.sh) verifies the archive before extraction, applies each listed patch with zero fuzz, builds without debug info so the binary does not depend on its build directory, and publishes the complete installation by a same-parent staging rename.
The identity records the source manifest, installer digest, inputs digest, platform and resulting binary digest.
Version `6.8` alone never identifies the corrected binary.

Bazel builds `//bazel/tools:prepush_strace` from the pinned source and patches.
The action runs pinned BusyBox, GNU Make, GNU Patch and Zig without the build host's command search path.
It writes a recorder without build-path debug metadata, so independent builds can share the same Bazel action result.
The Arm64 compiler target is `aarch64-linux-gnu`, without a glibc version suffix.
Bazel's [source manifest](../../bazel/tools/prepush-strace/source.json) pins the additional compiler compatibility patches.

Bazel tests declare the recorder as `prepush_strace` and get its path through `LEGION_PREPUSH_STRACE`.
Its pinned bytes do not change a test's key when that test does not declare it.
