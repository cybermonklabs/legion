# Notes for the dispatch-two-builds jobs' steps

`.github/workflows/ci-job-dispatch-two-builds.yaml` runs the release pairing and the same-build pairing as separate jobs.
The release job keeps separate Bazel units for the earlier builds, the Go suite and the browser suite.
It builds the earlier releases before the tests that read their output directories, through `bazel-test` when the build unit is reached and through a direct `bazel test` otherwise.
The browser unit keeps its own contracts, dashboard, server and Chromium steps.

## Archive mode takes the server and web app from the release image

`//packages/envoy/scripts:dispatch_previous_build` and `//packages/envoy/scripts:dispatch_first_rollout_build` run concurrently in archive mode.
Neither target passes `--checkout`, even when its resolved commit is `HEAD`, so each build uses a directory of its own.
Both targets declare `build-dispatch-build.sh` and `.github/scripts/repo-paths.sh` as inputs.
The workflow passes `GITHUB_REPOSITORY` through Bazel with `--test_env=GITHUB_REPOSITORY` so `repo-paths.sh envoy_image` derives the release image path from the calling repository.

On a cache miss, `packages/envoy/scripts/build-dispatch-build.sh` first tries the server and web app from the release image `<image>:<full sha>`.
On Linux with Docker and `timeout` on PATH, it pulls the image for `linux` and `go env GOARCH`, then reads the registry digest with `docker image inspect`.
It creates a container without starting it, copies `/usr/local/bin/envoy-dispatch` and `/srv/dispatch-web`, and removes that container by its ID even when a copy fails.
Docker verifies layer digests and applies layer deletions.
The pull has a 120-second bound and every other Docker operation a 60-second bound, each with a 10-second kill grace.
The pulled image remains in Docker's store.
An image whose server's `-X main.buildCommit` names another commit is refused.

Without Docker or `timeout`, on a non-Linux host, or when the image cannot be pulled or copied within those bounds, the script builds both parts from archive source and prints the reason.
It also falls back to archive source when the image's server names another commit.
In either case the archive supplies the install, contracts, `dispatch` command and test data.
Source web builds set `DISPATCH_BUILD=<sha>`; copied web bytes retain the image build's stamp.
Checkout mode remains source-only.

The script writes `ORIGIN` before `COMMIT`, with `source <sha>` or `image <image>@sha256:<digest> linux/<arch>` naming where the server and web app came from.
It prints `ORIGIN <dir>: <origin>` when it builds a directory and when it reuses a complete restored directory.
A complete directory from an older script that has `COMMIT` but no `ORIGIN` is left unchanged, with a note that its source was not recorded.
The two earlier builds' cache keys hash the build script, and `.github/workflows/ci-caches.yaml` fills their entries in main's scope.

## The same-build job admits dispatches only on main

`dispatch-two-builds-same` admits `merge_group`, `pull_request_review` and `schedule`.
It also admits `workflow_dispatch` only when `inputs.ref_is_main == 'true'`.
Every admitted event requires `bazel_units['dispatch-two-builds']['same'] != null`, read from the changes outputs in `inputs.ci-ok-changes`.
Pull-request runs and dispatches on other refs skip the job.

ci.yaml passes `.github/workflows/ci.yaml#needs.changes.outputs.ref_is_main` verbatim as the dedicated string input `ref_is_main`.
The changes job reads the ref once with the shell's case-sensitive `=` test.
It writes `true` only for `refs/heads/main` and `false` for all other refs, including `refs/heads/Main` and tags.
GitHub's expression comparisons ignore case, so this job uses that output instead of comparing `github.ref` directly.
The optional input defaults to the string `'false'`, so a caller that omits it cannot admit a dispatch.

## The same-build job builds in its checkout

After `bun install`, "Build this tree as the previous build" runs `//packages/envoy/scripts:dispatch_same_build` through Bazel.
That target invokes `build-dispatch-build.sh --checkout --commit HEAD`, with the output directory in `DISPATCH_PREVIOUS_BUILD`.
It is the single `--checkout` opt-in; the two release targets stay in archive mode.
`//.github/ci/jobs:dispatch-two-builds-same_steps` holds the HEAD source/input closure: the install, contracts, web app, dispatch command, server's Go sources and test data.

Checkout mode requires the resolved commit to equal `HEAD`, a clean `git status --porcelain` and an installed root `node_modules` directory.
The script then builds in the job's checkout with no `git archive` copy or second install.
After the build, `git status --porcelain` must still be empty.
If the build changes a tracked path or creates an untracked non-ignored path, the script fails, names each changed path, restores nothing and writes no `COMMIT`.

The server build warms the native Go build cache that `cmdtest.Build` reuses inside the Bazel-run `//packages/envoy/cmd/dispatch:dispatch_test`.
`cmdtest.Build` resolves its source directory through `testcheckout.Find()`, so its native `go build` runs in the same checkout rather than Bazel's runfiles tree.
Without `-trimpath`, Go keys a package's compile on its directory; a build in an archive directory would not warm the checkout's entry.
This reuse is separate from Bazel's `rules_go` compilation of the suite's test binary, which Bazel's caches hold.

The subsequent `bazel-test` step can invoke `dispatch_same_build` again because the target is also in unit `same`.
The script's complete-directory guard sees the matching `COMMIT` in `DISPATCH_PREVIOUS_BUILD` and returns without rebuilding.
That step also passes `--test_env=GITHUB_REPOSITORY` so every invocation receives the repository value.
