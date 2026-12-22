# The prepush strace recorder

The leak guard's recording push tests require `LEGION_PREPUSH_STRACE` to name an absolute path to an executable regular file.
They never search `PATH` and never skip for a missing recorder.
Parser-only tests and pushes with recording disabled need no recorder.

## Under Bazel

`//packages/daemon/internal/leakguard:leakguard_prepush_step_test` names the `prepush_strace` tool of `bazel/tools/defs.bzl`, and with-tools.sh sets `LEGION_PREPUSH_STRACE` to its runfile.
No other target reads the variable, and no target inherits it from the environment.
`//bazel/tools:prepush_strace` runs [the build script](../../bazel/tools/prepush-strace/build.sh) over the archive `@prepush_strace_source` fetches.
The action reads no network.
It needs the host's C build tools: GCC with the C library's headers, GNU make, patch, tar, xz, Python 3, glibc's `ldd`, GNU coreutils and Bash 4.2 or later.
The recorder's bytes are an input of the test, so a change to the recipe or the archive reruns it, and Bazel's caches serve the build to every machine whose recipe and archive match.
`//bazel/tools:tool_prepush_strace_test` and `tool_prepush_strace_x86_64_test` check that the recorder traces an executable started under it.

```bash
bazel test //packages/daemon/internal/leakguard:leakguard_prepush_step_test
```

## Install locally

A direct `go test` takes the recorder built by the hosted CI action's installer.
Use Linux with native `ptrace` support and the tools above, plus curl.
The installer needs network access to Launchpad.
Build on Ubuntu 24.04, the system of CI's `ubuntu-24.04` runner, whose own strace is this 6.8.
That installer uses the system kernel headers, with which this strace release fails to build on Debian 13.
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

[The Bazel source manifest](../../bazel/tools/prepush-strace/source.json) pins Ubuntu's strace 6.8 archive by URL, size and SHA-256. The build verifies the archive and applies the manifest's patches in order. The hosted CI action pins the same archive in its own manifest.
Both recipes carry [the upstream `next_event` correction](https://github.com/strace/strace/commit/3a4f0c7c3969ec6e25e729ed6b36a0391764a375). The Bazel recipe also applies `sched-attr.patch` and compiles with the bundled Linux headers.
Only `EINVAL` identifies a group stop.
`ESRCH` selects `TE_NEXT` so strace waits for the next event instead of issuing `PTRACE_LISTEN` for the stale stop.
Other errors fail with the upstream diagnostic.
No upstream build-system or regression-test changes are imported.

The direct installer verifies its archive and patch before use and publishes the complete installation by a same-parent staging rename.
Its identity records the source manifest, installer digest, combined inputs, platform and binary digest.
Version `6.8` alone never identifies the corrected binary.

## Hosted CI

The [`install-strace` action](../../.github/actions/install-strace/action.yml) builds the recorder from its own copy of the recipe, `.github/actions/install-strace`, and restores only the exact `prepush-strace-<os>-<arch>-<platform-hash>-<inputs-hash>` key.
There are no broad restore keys.
A miss builds from source, including on a pull request, in a merge group or in a train before main has filled the new key.
A hit must pass the installer's identity check.
Only main's [`ci-caches.yaml`](../../.github/workflows/ci-caches.yaml) fill saves entries.
A runner image rollout changes the platform identity, so each new image builds from source until main fills its key.
Launchpad is the single archive source, following the verified Ubuntu-download pattern of `install-zsh` rather than a CI-tool release-asset row.

Each `test-x86_64` leg of `.github/workflows/ci.yaml` installs the recorder before `setup-bazel` and puts its `bin` directory first on `PATH`.
The runtime-input census therefore hashes the same fixed binary and its resolved libraries into `LEGION_RUNNER_TOOLS` that `LEGION_PREPUSH_STRACE` names.
The `test-arm64` and `test-browser` legs do not install it.
See [the daemon CI notes](../../.github/ci-notes/ci-job-daemon-go.md#why-the-push-recorder-is-built-before-bazel-setup) and [the cache notes](../../.github/ci-notes/ci-caches.md#the-prepush-strace-recorder).
