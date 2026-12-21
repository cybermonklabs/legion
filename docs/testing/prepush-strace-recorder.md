# The prepush strace recorder

The leak guard's recording push tests require `LEGION_PREPUSH_STRACE` to name an absolute path to an executable regular file.
They never search `PATH` and never skip for a missing recorder.
Parser-only tests and pushes with recording disabled need no recorder.

## Under Bazel

`//packages/daemon/internal/leakguard:leakguard_prepush_step_test` names the `prepush_strace` tool of `bazel/tools/defs.bzl`, and with-tools.sh sets `LEGION_PREPUSH_STRACE` to its runfile.
No other target reads the variable, and no target inherits it from the environment.
The tool is `//bazel/tools:prepush_strace`, a build action that runs [the installer](../../.github/actions/install-strace/install.sh) with `--archive` over the archive MODULE.bazel's `@prepush_strace_source` fetches.
The action reads no network.
It needs the host's C build tools: GCC with the C library's headers, GNU make, patch, tar, xz, Python 3, glibc's `ldd`, GNU coreutils and Bash 4.2 or later.
The recorder's bytes are an input of the test, so a change to the recipe or the archive reruns it, and Bazel's caches serve the build to every machine whose recipe and archive match.
`//bazel/tools:tool_prepush_strace_test` and `tool_prepush_strace_x86_64_test` hold the recorder to `source.json`'s version and to tracing a child's `execve` with the push rig's own flags.

```bash
bazel test //packages/daemon/internal/leakguard:leakguard_prepush_step_test
```

## Install locally

A `go test` outside Bazel takes the recorder the installer builds.
Use Linux with native `ptrace` support and the tools above, plus curl.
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
`install.sh --archive <file> <dest-dir>` builds from an archive already fetched, held to `source.json`'s size and SHA-256, and downloads nothing.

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
It is the one pin: `@prepush_strace_source` reads the URL and SHA-256 from it, and the installer holds the archive to its size and SHA-256 again.
Its `patches` list pins [the C-only backport](../../.github/actions/install-strace/next-event.patch) of [the upstream `next_event` correction](https://github.com/strace/strace/commit/3a4f0c7c3969ec6e25e729ed6b36a0391764a375) by SHA-256.
Only `EINVAL` identifies a group stop.
`ESRCH` selects `TE_NEXT` so strace waits for the next event instead of issuing `PTRACE_LISTEN` for the stale stop.
Other errors fail with the upstream diagnostic.
The manifest also pins [the upstream compatibility fix](https://github.com/strace/strace/commit/3b6f69aa273f67403b4f02487cc16d549b3c7717) for glibc 2.41 and newer, whose headers already provide `struct sched_attr`.
No upstream build-system or regression-test changes are imported.

The checked-in installer verifies the archive before extraction, applies each listed patch with zero fuzz, builds without debug info so the binary does not depend on its build directory, and publishes the complete installation by a same-parent staging rename.
The identity records the source manifest, installer SHA-256, combined inputs hash, platform (`uname -s`, `uname -m`, the first GCC and libc version lines) and resulting binary SHA-256.
Version `6.8` alone never identifies the corrected binary.

## Hosted CI

No CI step installs the recorder: the legs build `//bazel/tools:prepush_strace` as any other Bazel action, or take it from the remote cache.
See [the daemon CI notes](../../.github/ci-notes/ci-job-daemon-go.md#where-the-push-recorder-comes-from) and [the cache notes](../../.github/ci-notes/ci-caches.md#the-prepush-strace-recorder).
