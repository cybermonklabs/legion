# Notes for the worker image's build

The derivations and the history of `.github/workflows/worker-image.yaml`, of the image target
`//packages/daemon:worker_image` that CI runs and the archive it tests, and of the `.github/workflows/e2e.yaml#head-worker-image`
job, which dispatches that workflow, each of which points into this file. Each `# why:` line of
those names the section below that holds the derivation or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Where CI builds the worker image

CI builds packages/daemon/docker/worker.Dockerfile through its Bazel target,
`//packages/daemon:worker_image_archive`, one cacheable action: `docker buildx build --network=none` for linux/amd64, on a builder it makes from the pinned BuildKit image with no network ([its section](#why-the-build-makes-its-own-network-less-builder)), into an OCI archive and its metadata, with fixed build arguments ([their section](#why-the-image-targets-build-values-are-fixed)) and no push.
Every byte the build reads is an input of that action: the context tar of `//packages/daemon:worker_image_context`, the Dockerfile, the base images and named contexts of `packages/daemon/docker/contexts.bzl`, each prepared by a repository rule of `bazel/oci/inputs.bzl` that checks its sha256, and the build arguments.
The image target `//packages/daemon:worker_image` is the test of that archive: it reads the archive's metadata alone (`oci_archive_test`, `bazel/oci/defs.bzl`), tagged `x86_64`, `image-inputs`, `oci-archive` and `merge-group-placement`.
So a run whose image inputs are unchanged is served the archive's action and the test from the remote cache and downloads no archive, and a change to the recipe, to a lock or to a file's mode builds the image again.
The tag `merge-group-placement` keeps the target off pull requests, where the selection would pick it only when an input of the image changed, which is always a miss of ten minutes or more: a `test-x86_64` leg runs it in every merge group, train and daily run, and on a dispatch of `main` or of `test-x86_64`.
This is a placement, not a measured `slow` test: the worker build and the real-cluster sandbox rigs that need a head-built image keep their merge-group and daily placement.
The [selection rules](ci-job-targets.md#slow-tests-and-placements) tell placements from slow tests.
The Dockerfile's last step runs `legion probe-image` on the image it built, so a build that ends is a probed image.
ci.yaml no longer calls worker-image.yaml: that workflow is the publishing build, which
`release.yaml` calls on a push to main and a dispatch of worker-image.yaml runs on any branch, and
neither ci.yaml route pushes or attests an image.

The final probe runs the image's own `legion`, both Oh My Pi plugins and the Claude lane.
A change that breaks any of them fails the leg that built it, and with it ci-ok, before it merges.
Before the final probe, a runtime-stage RUN invokes `packages/daemon/docker/legion-carry-check/check.sh` by bind mount.
It runs the image's `legion-carry` from PATH on a branch that edits a Markdown section and a text file before main splits the Markdown file and renames the text file.
It checks exit 0, the two merge parents, the edits at their new paths, the renamed source's absence, and every other path against main byte for byte, including the split source's skeleton.
The script and its fixture do not ship, and its scratch repository and caches are removed on every exit.
`.github/scripts/check-image-trigger-paths.sh` fails when the image target's data miss a file the build reads.

Main's published image comes from `release.yaml`'s call of worker-image.yaml, which builds and probes the image or keeps the image its commit's tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).

## Why the image target leaves out daemon test files and testdata

The image's context, `//packages/daemon:worker_image_context`, holds packages/daemon, packages/envoy and packages/pi-legion by their `context_tree` aggregates, and packages/contracts and the tools packages `legion-carry` builds from by their `context_files` filegroups.
`bazel/tree-aggregates.sh` writes the aggregates, and the Go macros of `bazel/go/defs.bzl` declare each Go package's `context_files`.
A package's `context_files` is every file of it but its Go test files and its testdata (`CONTEXT_EXCLUDED`: `**/*_test.go`, `**/testdata/**`).
So a change to only daemon or tools Go test files, or only files under a directory named `testdata`, reaches no source of the image's context, and the archive's key stays as it was.
The root `.dockerignore` drops the same kinds of file from the build's context.
Its lines `packages/daemon/**/*_test.go` and `tools/**/*_test.go` stand beside Envoy's `packages/envoy/**/*_test.go`, and its line `**/testdata/**` drops every testdata directory.
The context's sources then leave out what the context lacks of those two kinds.
The contracts context also excludes the two generated OpenAPI documents and two generated TypeScript modules.
The worker image generates them from the committed schema entries in its plugin stage before packing.

The reads below found no image build from the root context that reads either kind of file.
The worker Dockerfile's go stage builds `./cmd/legion`, Envoy's `./cmd/cipher` and tools' `./moves/cmd/legion-carry`, its go-notices stage runs go-licenses over the same three, and no stage runs `go test` or `go vet`.
Its separate proxy-replay stage builds `./proxyreplay/cmd/proxy-replay` from tools, which serves the WebKit gate and the three Go module downloads from their recorded proxies; the command imports only the standard library and `tools/proxyreplay`.
`go build` compiles no `_test.go` file into a binary.
On 2026-12-05 `go list -deps` read the closure of each Go binary an image of the root context then built, and listed no package that embeds a testdata path and no `packages/envoy/internal/testnats`, the test-helper package whose `packages/envoy/internal/testnats/grant.go` embeds two testdata files.
The closures were 1,462 packages for the worker image's `./cmd/legion`, 646 for `./cmd/cipher`, which the worker and Envoy images both build, 1,079 for the Envoy image's `./cmd/listener`, `./cmd/dispatch` and `./cmd/cipherd` together, and 207 for the merge-window image's `./cmd/merge-window`.
That read covers the embed patterns and the imports of those closures; it is no survey of every file of the repository.
`.github/scripts/check-image-build-inputs.sh`, the Bazel test `//.github/scripts:check_image_build_inputs`, which a test leg runs on every change, fails a Bun build of an image stage that imports a file the root `.dockerignore` drops, the worker image's plugin stage and the Envoy image's web stage among them; it does not read a file a build opens by path at run time.
The Envoy and merge-window builds share the root `.dockerignore`, so the `**/testdata/**` line narrows their context too.
Their image targets are built in a test leg wherever a change reaches them, on the tree a merge group lands as on a pull request's.

`.github/scripts/check-image-trigger-paths.sh` holds the image target's data to the context.
It refuses data that miss a file the context keeps: with the daemon test line gone from the `.dockerignore`, the data would leave out test files the build copies, and the check names one.
It refuses too data that hold a file no build reads, outside a directory a COPY reads; nothing but `CONTEXT_EXCLUDED` keeps a test file out of the data.

## Why the build writes Claude Envoy's skill links

`packages/claude-envoy/skills/<name>` is a tracked symlink to `../../../skills/<name>`, and the plugin stage's `scripts/build.ts --out` copies what each link reaches.
Bazel keys a source symlink by the file it reaches and never by its target text, and no repository rule records that text either: in Bazel 8.9.0 `rctx.watch` records a directory as `DIR`, and `watch_tree` and `readdir(watch=...)` record names, types and resolved digests.
So a link changed to `../../../skills/./envoy`, to an absolute checkout path, or to a path the stage does not copy would leave `//packages/daemon:worker_image_archive`'s key unchanged while a fresh build gave another image or failed.

The root `.dockerignore` therefore leaves the links out of the context, and the build takes the skill names in its `CLAUDE_ENVOY_SKILLS` argument, joined by commas.
`worker_image_archive` reads them with `//packages/claude-envoy:skill_names`, a glob of that package's `skills/` whose directory listing Bazel tracks, through the Make variable `$(CLAUDE_ENVOY_SKILLS)` in its `build_args`, which its `make_variables` expands.
The build step of `worker-image.yaml` lists the same directory of its checkout.
The plugin stage sorts the names, refuses an empty list, a repeated name, a name outside `[a-z0-9-]` and a name with no directory under the copied `skills/`, and writes each link as `scripts/pack-skills.sh --restore` writes it, before `build.ts` runs.
The image then depends only on the set of names and on the repository's skill files, which `//skills:tree` binds.
The package's links stay its source, and `pack-skills.sh`'s prepack still refuses a link of any other form when the release packs the plugin.

## Why the worker image reads the tools module

`legion-carry` is a separate executable of the tools module, not a package the daemon links.
The root `go.work` uses `./tools` beside the daemon and Envoy modules, so the image builds it in the same workspace as `legion` and `agent-secrets`.
The go-modules stage copies `tools/go.mod` and `tools/go.sum` and drops only `./packages/envoy/infra` from its copy of `go.work`.
Its one `go mod download` then serves `legion-carry` too, before the stage removes the version lists and the checksum database cache.
On 2026-12-09 every requirement of `tools/go.mod` was also a requirement of `packages/daemon/go.mod` or `packages/envoy/go.mod` at the same version, so the tools module added no module to that download.
`.github/scripts/check-go-work-sum.sh` holds the root `go.work.sum` and each used module's `go.sum` to what a download in the root workspace needs, and each module's `go.mod` to the workspace's resolution.
The go-notices stage reads the carry's licenses in `/src/tools` under the same `go.work`, and the go stage builds it there with `CGO_ENABLED=0`.

The go-source stage copies only `tools/moves/cmd` and `tools/moves/internal` from tools.
The context excludes tools' `_test.go` files, every `testdata` directory, and `internal/testrepo` and `internal/splittest`.
Only tests import those two helper packages.
The moves registry and README are not image inputs.
The separate proxy-replay stage copies the tools module's `go.mod`, the Go files at the top of `tools/proxyreplay` and its `cmd/proxy-replay` directory, and builds with no workspace or network.
The TypeScript bridge, its manifest and its lockfile remain inputs under `internal/tsbridge`.
The image target holds `//tools:go.mod`, `//tools:go.sum` and the `context_files` of `tools/moves/cmd/legion-carry` and of each of the eight `tools/moves/internal` packages the context keeps.
The target also holds `//tools/proxyreplay:context_files` and `//tools/proxyreplay/cmd/proxy-replay:context_files`, and the two shared apt installer scripts that its locked package transactions bind.
It holds no file of `internal/testrepo` or `internal/splittest`, so a change to only those two packages, or only to tools' Go test files or testdata, reaches no target of the job's unit.

On 2026-12-09, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C tools list -deps ./moves/cmd/legion-carry`, which reads the root `go.work`, listed 178 packages.
Its first-party closure contained the command and `internal/{carry,check,gitx,manifest,refuse,transform,tsbridge,vcs}`.
Neither `internal/testrepo` nor `internal/splittest` appeared.
The only package with embed patterns or embedded files was `internal/tsbridge`, which embeds `bridge.ts`, its `package.json` and its `bun.lock`.
No package in that closure embedded a `testdata` path.
This reading covers the carry's production imports and embeds, not every file in the tools module.

The release caller's push paths and `LEGION_VERSION_ARGS` cover the same tools inputs and exclusions, including the build-only replay command, and the two shared apt installer scripts.
`LEGION_VERSION_ARGS` names them so a tools-only or installer-only fix releases a legion version whose pin can deliver the image.
Its `:(exclude)` pathspecs exclude tools' test files, testdata and both helper packages.
`release-push.sh` passes those pathspecs to `release-bump.sh`, which gives them to `git rev-list` and `git log` unchanged.
`.github/scripts/check-image-trigger-paths.sh` reads the Dockerfile and context to check the image target's data and the release push paths.
`.github/scripts/check-legion-release-paths.sh` reads the daemon binary's dependency closure and the module files of the root workspace, so it does not check the carry's source paths.

## The worker image's Go module downloads read recorded proxies

Three RUNs of worker.Dockerfile download Go modules: the go-modules stage's, for the root workspace without `packages/envoy/infra`; the gopls stage's, for `packages/daemon/docker/gopls`; and the go-licenses stage's, `scripts/go-third-party-notices.sh --download` for `scripts/go-licenses`.
Each runs with no network, under `proxy-replay`, which sets the download's proxy variable to its own loopback address (`GOPROXY`, or `GO_LICENSES_PROXY` for the script) and serves only the answers of one recorded proxy.
The records are `packages/daemon/docker/gomod/workspace.lock.json`, `packages/daemon/docker/gopls/proxy.lock.json` and `scripts/go-licenses/proxy.lock.json`: each row is a path go asked proxy.golang.org for, with the status, content type and SHA-256 of the answer.
The repository rule `recorded_proxy` (`bazel/oci/inputs.bzl`) downloads each row's answer from proxy.golang.org with that SHA-256, and the build gets the tree as the named contexts `gomod-workspace`, `gomod-gopls` and `gomod-go-licenses`.
`proxy-replay` checks every answer against its row again before the download starts.
go.sum and go.work.sum still bind each `.mod` and `.zip`; the record also binds each `.info` answer, whose `Version`, `Time` and `Origin` the workers' go reads from the shipped module cache and which no go.sum binds.
A go.mod, go.sum or go.work.sum change that asks for another file makes `proxy-replay` exit 1 and name the path.
`packages/daemon/docker/relock.sh gomod <workspace|gopls|go-licenses>` records the lock again: it runs the stage's download on the module files the stage copies, in the image of the go-base stage's FROM, under `proxy-record` against proxy.golang.org.
It refuses a record holding an answer that is not a version-fixed `.info`, `.mod` or `.zip` (a version list, a checksum database lookup), since one means a go.sum or go.work.sum lacks a checksum.
The workspace download runs without `packages/envoy/infra`, which selects some versions the four-module workspace does not, so `go.work.sum` also holds their checksums; `.github/scripts/check-go-work-sum.sh` checks the four-module workspace, and for the image's a missing checksum fails the download (proxy-replay names `/sumdb/sum.golang.org/supported`) and the relock.

## The APT fixtures

Each apt lock is version 2: its rows are `name version architecture sha256 filename url`, where `url` is the URI `apt-get --print-uris` printed, with `http://snapshot.debian.org/` written as `https://snapshot.debian.org/`.
`apt_lock_debs` (bazel/oci/inputs.bzl) downloads each row by its sha256 into the context `debs-<stem>`, and the image's apt RUNs run `scripts/apt-install-locked.sh <lock directory> <stem> <debs directory>` with `--network=none`: no `apt-get update`, no download, and a source list and parts of `/dev/null`.
`scripts/apt-lock-check.sh` (`//packages/daemon:worker_image_apt_locks_test`) fails a lock whose request fields, stage FROM or PGDG key pin moved without it, naming `packages/daemon/docker/relock.sh apt <stem>`, which recaptures the lock in the request's base image.

`bash scripts/apt-lock.test.sh` keeps the native amd64 and arm64 URI parser cases, including escaped epochs and malformed-row refusals, checks the version 2 rows, and replays the real generator over captured package records and downloads.
A `--print-uris` package row has a quoted URL, cache filename and byte count, with an optional checksum field.
The resolver takes the required SHA256 from the authenticated index record for the exact package, version and architecture, never from that optional field.
The generator downloads each row from its URL with `apt-helper download-file`, held to the row's SHA256, and verifies the lock with the offline installer before it publishes it.
The generator replay compares its complete output with the native locks in `scripts/testdata/apt-lock`, refuses a captured package record after its SHA256 field is removed, and checks that parser or installer failures publish no final lock.
`bash scripts/apt-install-locked.test.sh` replays the actual installer over a debs directory: a baseline succeeds with no update or download; a changed .deb, a changed lock SHA256, an extra or missing .deb, a missing lock and a wrong-architecture lock fail before the install transaction, and no debs directory is a usage error (exit 2).
The installed-version mismatch is a post-install check: it must stop the helper after the transaction, before later package checks, and leave the apt sources as they were.
Both harnesses use closed command stand-ins inside disposable, CPU- and memory-limited instances of the pinned Debian CI image, with read-only source mounts, bounded tmpfs, no network and container and anonymous-volume cleanup, so they need the runner's Docker.
Every stand-in refuses unrecorded arguments.
The captures in `scripts/testdata/apt-lock/native` were recorded by `scripts/apt-lock.sh` on each architecture's own GitHub runner.
These fixture replays do not prove signed-index resolution, native cross-execution or a built image.

## The worker image's notices lock

The worker image's notices stage installs 32 files of GitHub repositories at their release tags: the nineteen license and notice files it ships, agent-browser's vendored React DevTools `installHook.js`, whose license head it ships, and the twelve lockfiles and module files its sections link to.
`packages/daemon/docker/notices.lock` binds each of those files to a commit and to the SHA-256 of the file at that commit.
The repository rule `notices_lock_files` (`bazel/oci/inputs.bzl`) downloads each from `https://raw.githubusercontent.com/<repo>/<commit>/<path>` with that SHA-256, and the build gets them, with the lock beside them, as the named context `fetch-notices`.
The stage's RUN has no network: it refuses a lock whose tag for a read is not the tag the build's pins name ("run tools/notices-lock"), checks each file's SHA-256 again, and installs it with `install -m 0644`, since a named context's files are 0555.
The lock is a TSV file: a header line that names the columns `repo`, `tag`, `commit`, `path` and `sha256`, then one row for each read, sorted by repo, tag and path, with a newline after every line.
`packages/daemon/docker/relock.sh notices <codegraph node version file>` writes it: it runs `go run ./tools/notices-lock <checkout root> <codegraph node version file> packages/daemon/docker/notices.lock` from the checkout root.
notices-lock reads the pins as the stage reads them, from `.omp-pin`, the `@colbymchenry/codegraph` dependency of `packages/daemon/docker/codegraph/package.json`, and the `ARG <name>=<value>` lines of worker.Dockerfile, and it spells each tag as the stage spells it.
No pin file holds the version of the Node.js inside the CodeGraph bundle, whose LICENSE the stage reads: the second argument is a copy of the `/out/codegraph-node-version` that a build of worker.Dockerfile's plugin-deps stage writes, and the writer refuses to run without it rather than read the `node` on `PATH` or `ARG NODE_VERSION`, which is the image's other Node.js.
It resolves each tag with `git ls-remote https://github.com/<repo>.git refs/tags/<tag> 'refs/tags/<tag>^{}'`, which reads no git configuration of the machine or the user, and takes the commit an annotated tag peels to; a ref listed with two objects, or a tag not listed, fails the run.
It reads each file from `https://raw.githubusercontent.com/<repo>/<commit>/<path>` and hashes its bytes as they arrive, one read at a time and with no retry.
It replaces the lock whole, and only after every pin, tag and read succeeded: a failure names its source and leaves the earlier lock as it was.
Its Go tests resolve the captured `git ls-remote` answers in `tools/notices-lock/testdata/ls-remote`, each file headed by the command that printed it, and run the writer against local git repositories and a local HTTP server, with no network.

## The tar-build image is published before the worker pins it

`.github/tar-build/tar-build.Dockerfile` carries only the tar stage's Alpine 3.24.4 base and its apk package list.
The worker keeps source compilation, builder setup and every tar assertion, and its tar stage starts from the tar-build image's digest with no `apk add` of its own.
`image-publish.yaml`'s `tar-build-image` job calls `.github/workflows/ci-image-build.yaml` as the browser and pgvector-textsearch jobs do, for its one registered platform, `linux/amd64`, and `//:tar_build_image` builds the recipe in a test leg wherever a change reaches it.
The recipe has a directory of its own: `ci_images.recipe_sha256` hashes every file of a recipe's directory, so a tar-build Dockerfile beside the browser's would move the browser image's recipe hash, and with it the browser digest every browser job pins.

## Why the workflow has build-only and attest-only calls

`release.yaml` calls this workflow twice in one run.
Its build-only call sets `skip_attest`, builds the image and pushes its `sha-` tag, or keeps the image that tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
Its attest-only call sets `attest_digest` to that digest and skips the build.
It attests after the caller's own publish job, only when the build-only call built and pushed the image.
The attest-only call also sets `skip_attest` when the plugin pair did not publish or the build-only call's `kept` output is `true`.
When the build-only call kept an image, both jobs in the attest-only call skip, so that call reports `skipped`.
`worker_image_release` admits a skipped call only together with the build-only call's `kept=true`, then verifies that digest before tagging or naming it.
A failed or cancelled attest-only call remains refused even with `kept=true`, as does a skipped call without it.

release.yaml's calls are the only callers; no workflow of CI calls it.
A `workflow_dispatch` run also leaves both inputs unset and keeps the default `publish: true`, unless the caller changes it.
A dispatch attests only an image it built and pushed; when it keeps an existing image it attests nothing.
The build job runs when `attest_digest` is empty, including `release.yaml`'s build-only call.
`.github/scripts/check-image-trigger-paths.sh` admits this call-mode term.

## Why the workflow declares these permissions

This workflow has no `pull_request` or `merge_group` trigger of its own, and no workflow a pull
request or a merge group runs calls it.
The legion version tag and the release note run in `release.yaml`'s own `worker_image_release` job.
The release note needs `contents: write`.

The workflow's block applies to the build job, which declares none: `contents: read` for its
checkout, `packages: write` for the push, and `attestations: read`, the scope of its kept step's
read of the tagged image's attestations on a release build
([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
The `attest` job declares its own block, `id-token: write` for the OIDC token Sigstore issues the
signing certificate for and `attestations: write` to store the attestation
(`.github/workflows/worker-image.yaml#attest`). GitHub holds every caller to every scope those
blocks declare, so `release.yaml`'s calls grant them all.
A dispatch on a branch gets these scopes too; its attestation is still refused, because its
certificate names the branch, never `refs/heads/main`.
`docs/kubernetes.md`, "Pin by digest, never by tag", gives the verification command.

## Why the CI build pushes and attests nothing

The archive target builds the run's tree into an OCI archive in Bazel's output and stops there:
the Dockerfile's last step has run `legion probe-image` on the image by then, and nothing pushes
the archive. A merge group's commit is the one main gets when the group merges: the queue lands
a group by pushing its tested head onto main (.github/workflows/main-bypass-check.yaml says so),
and main takes a group's commits as the group built them (scripts/daemon-contract-order.sh). A push
from the group would publish a `sha-<12>` tag of main's next commit that no run of main attested; a
non-release run on that push would then keep an image main never built and could not attest it as
main's build.

worker-image.yaml's push and its Record digest step require `inputs.publish`, and the `attest` job
requires the same term alongside its build-result and `skip_attest` terms. Its callers keep the
default true and push, or keep the image their commit's tag names, and attest only a digest they
built and pushed: release.yaml's two calls, on a push to main or a dispatch of release.yaml, and a
dispatch of worker-image.yaml itself, of main or of a branch. A dispatch with `publish: false`
builds and probes and pushes nothing.

## Why the build is grouped by commit and never cancelled

Concurrency is job-level rather than workflow-level because this file is a called workflow.
Job-level concurrency behaves identically for its two triggers, `workflow_call` and `workflow_dispatch`.
`BUILT_SHA` is `github.sha`, the commit the build uses and the `sha-` tag names.
That is the triggering commit for `release.yaml`'s call and for a `workflow_dispatch`.

The build job's `concurrency` is `group: worker-image-${{ github.sha }}` with
`cancel-in-progress: false`: one group per built commit. A run of one commit shares no group with
another commit's, so a pending run of one commit never drops another's, and no run cancels a build
that has started. A build of the same commit that is still pending is cancelled, though, when the
next one is queued, and `.github/scripts/dispatch-worker-image.sh` then takes instead a
successful dispatched run of the commit, else the oldest one still queued or running.
While each pull request called the file, its builds shared one group per pull request
number, with cancel-in-progress on pull_request, so a newer head's build cancelled an older
head's; no pull request calls the file now.

Two runs of one commit do share a group: release.yaml's build on a push to main, and a dispatch of
worker-image.yaml at that same commit. A dispatch of worker-image.yaml at a commit another run is
building waits for that build, and then keeps the image that build pushed without reading
attestations or labels and without adding an attestation
([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
GitHub keeps one running and one pending run a
group, and a newer run replaces the pending one whatever cancel-in-progress says: a manual
`gh workflow run worker-image.yaml` at main's commit can replace release.yaml's pending build.
release.yaml's worker_image then fails, so worker_image_attest and worker_image_release skip and
nothing names an unattested image: that fails closed. Of a release run's two calls only the
build-only one's build enters the group: the attest-only call's build skips on its `if:`, and a
job its `if:` skips enters no job-level group.

## Why the build keeps the image its commit's tag already names

The step "Keep the image the commit's tag already names" (id `kept`) runs `.github/scripts/worker-image-keep-tag.sh` before the build step.
It runs after the registry login because the tag read uses that credential.
The script reads `sha-<12 hex of BUILT_SHA>`, the tag this run would push, from the `meta` step's `tags` output, with the runner's `docker buildx imagetools inspect`.
Every later read names the digest that tag gave, so a push to the tag meanwhile changes nothing the step decides.
Where it keeps that image, it writes the image's digest as the step's `digest` output and `kept=true`.
The build step's `if:` then skips the build.
The Record digest step hands that digest on as the job's `digest`, `ref` and `image` outputs, as it hands on a build's.
The build job and the reusable workflow also expose `kept`, so both this workflow's `attest` job and release.yaml's attest-only call attest nothing the run kept.

A tag moves when a second build of its commit pushes, and that build pushes another digest, since the build is not reproducible.
A release names its image by digest, so after such a move the commit's tag names an image other than the one the release names.
The tag cannot say which run pushed the image under it: every run of this workflow holds `packages: write`, a branch's dispatch among them, and a branch can edit the workflow to push any digest under the tag.
Only the image's attestation says that a run on main built it ([its section](#why-the-image-has-a-github-attestation)).
A run attests only a digest it built and pushed; a kept digest gets no new attestation from the keeping run.
That boundary lets non-release runs keep a tag during the interval between a build's push and its attestation without claiming another run's build as their own.

Only a release's own build may move an existing `sha-<commit>` tag:

- The registry holds no such tag: the run builds, probes and pushes, as before.

- A non-release run finds the tag: it reads only the digest, keeps that image and attests nothing.
  It reads no attestations, runs no `gh attestation verify` and reads no labels.
  This covers a dispatch from a branch or main, a push run with no release version, and the dispatch that `.github/workflows/e2e.yaml#head-worker-image` makes.

- A release build finds the tag: it keeps the image only when main's attestation for this commit verifies and the image's `org.opencontainers.image.version` label equals the release's version.
  The `meta` step's non-empty `release_version` output marks a release build: on main with `legion_version` set, it is the version the same step writes as the version label.
  The script receives it as `RELEASE_VERSION`; every other run receives an empty value.
  The verify uses the consumers' terms from `docs/kubernetes.md`, "Pin by digest, never by tag", also used by `.github/workflows/release.yaml#worker_image_release`: `--repo` this repository, `--cert-identity` this workflow at `refs/heads/main`, `--source-ref refs/heads/main`, `--source-digest` `BUILT_SHA` and `--deny-self-hosted-runners`.
  Only an attempt of that release writes its version as the label on main, so a release keeps only an image that an earlier attempt of it built and attested.

- Otherwise the release builds, probes and pushes its own image and moves the tag to it.
  This includes a tag with no provenance attestation, one whose attestations all fail the terms, or an image with a different version label.
  A rerun whose earlier attempt attested no image therefore builds again.

On a release build the step tells "no attestation passes" apart from a read that failed.
It first reads the image's provenance attestations in this repository with `gh api`, as gh's verify reads them, and GitHub answers 404 where it holds none: the release builds.
gh's verify passes that 404 on as it passes any refused read, so the step reads the HTTP status line, not gh's words.
After a 200 it runs the verify, and only three last lines of gh's say that no attestation passes the terms: `Error: no attestations found`, `Error: verifying with issuer "<org>"` and `Error: expected <field> to be <want>, got <have>`.
The script's comment names the gh version, v2.106.0 as the ubuntu-24.04 runner ships it, and the source file of each line.

The script fails the job, and so hands no digest on, in these cases:

- buildx refuses the read of the tag, and its last line is not its own line for a tag the registry does not hold, `ERROR: <image>:<tag>: not found`.
  That is the reading of `release-envoy-listener.yaml`'s Determine latest step, and `.github/scripts/release-push.test.sh` records buildx's other answers, a 5xx and a token endpoint's 404 among them.
  A read of either as no tag would build and move a tag a release names.

- buildx answers a digest that is not `sha256:` and 64 lowercase hex digits.

- On a release build, GitHub answers the attestations read with a status other than 200 or 404, or gh gets no answer.

- On a release build, gh's verify fails with any other last line: a 5xx, a refused token, a Sigstore trust root gh could not fetch, a later gh that words the three otherwise, or no gh at all.
  A failed verify of an image that main did attest must not build and move a tag a release may name.

- On a release build, buildx cannot read the image's labels, or its answer is not valid label JSON.

The version label is its builder's text, so the script prints it with bash's `%q`: a newline in it cannot start a line the runner reads as a workflow command.

A call with `publish: false` skips the step, so its build runs whatever the registry holds, and pushes nothing ([its section](#why-the-ci-build-pushes-and-attests-nothing)).
The build job's concurrency group is the commit ([its section](#why-the-build-is-grouped-by-commit-and-never-cancelled)).
Two runs of one commit therefore never read the tag at once: the later run reads what the earlier one pushed.
The concurrency group ends with the build job, not with the attestation after `publish`.
A release pushes its image before the attest-only call after `publish`.
A non-release run can therefore find that image before its attestation exists.
It keeps the image and attests nothing, so it cannot replace the image the release will name.

A dispatch on main also keeps an existing tag without attesting it, so the image has main's attestation only where a run on main built it.
If another run pushed a non-release commit's tag first, a later main run keeps that image without adding main's attestation.
Agent-infra's legion-pins check refuses a hand pin of that image.
Pin a release's image, or the image of a later main commit whose tag main's own run pushed first.

`.github/scripts/check-image-trigger-paths.sh` reads the build step's `if:` as a gate, and its PINNED_IMAGE_GATES entry for the term `steps.kept.outputs.digest == ''` gives the argument that admits it.
`.github/scripts/worker-image-keep-tag.test.sh` runs the script against a stand-in `docker` and a stand-in `gh` for each case above.

## Why the contract-order step keeps its pre-cutover branch

The stamp records the built commit's contract entries in main's merge order.
The Dockerfile's Go stage links it into `legion` (`scripts/daemon-contract-order.sh`).
The Docker build cannot read it because `.dockerignore` leaves out `.git`, so the workflow reads it before the build.
The checkout is one commit deep.
The order needs the built commit's history back to main's first-parent line and main's own history.
The step fetches both without blobs because the script reads commits and trees alone.

On main, the stamp is the order every later build of main extends.
A commit a merge group built is stamped in the order main takes it.
A branch's commit is stamped as the branch holds it, and no production project runs such an image.
A commit after the cutover declares no `const DaemonAPIVersion = <n>` line.
Its build refuses an empty stamp rather than link an unstamped `legion`.

The build job's contract_order step writes an empty stamp, and stops, for a commit whose version.go
still declares `const DaemonAPIVersion = <n>`: a commit from before the cutover to entry files
(dispatch://INFRA-1569), which holds no scripts/daemon-contract-order.sh and whose Dockerfile takes
no stamp. Without the branch, the step would fail there on the missing script. The step runs from
the copy of worker-image.yaml its caller selected, and checks out `BUILT_SHA`, which is
`github.sha`, the commit of the run that calls or dispatches it; the two need not be one revision.
A pull request's build paired them that way: it ran the merge ref's copy of worker-image.yaml and
checked out the pull request's head, so a head from before the cutover met a copy of the step from
after it.

This repository's current callers select the copy at the commit they build. release.yaml's two
calls name `./.github/workflows/worker-image.yaml`, which GitHub reads at the caller's commit, and
a dispatch of worker-image.yaml runs the file at the ref whose head it checks out. Each of those
builds a commit from after the cutover, so none of them takes the branch.
worker-image.yaml is a public reusable workflow, though: a workflow of another branch or of a fork
can call `cybermonklabs/legion/.github/workflows/worker-image.yaml@<ref>`, and that build checks out
the calling commit, which can be older than the revision it called. For such a build of a commit
from before the cutover, the branch writes the empty stamp that commit's Dockerfile expects. The
step's lines stay as they are: check-image-trigger-paths.sh pins them in BUILD_PLUMBING_STEPS, and
worker-image-contract-order.test.sh runs them, its first case being that branch, so a change that
removes the branch changes both.
The pinning check reads the script as an input computed into the image build.

## Why the build derives the image repository

`.github/scripts/repo-paths.sh` derives the image repository from `$GITHUB_REPOSITORY` rather than a name written in this workflow.
Moving the repository to another owner or name therefore moves the image with it.
The build tags that image and pushes it only when `publish` is true and the kept step found no image to keep.
The `attest` job attests only a digest the same run built and pushed, under the same publication condition.

The build job derives the name because the `attest` job holds `id-token` and `attestations: write`.
That job runs no script at all (`.github/scripts/check-release-credentials.sh`).
It reads the repository from the build's `image` output, or from the caller's `image` input when the build job skipped.
`$GITHUB_ENV` gives later build steps the same `${IMAGE}` they always read.

## Why the builder skips its teardown

The buildx step sets `cleanup: false`, as `.github/scripts/check-action-pins.sh` requires of every buildx step ([the rule's note](ci-job-lint.md#why-every-buildx-step-skips-the-builders-teardown)).
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) on a runner GitHub discards when the job ends.
This build measured that teardown.
[Job 145770431233 of run 47550988866](https://github.com/cybermonklabs/legion/actions/runs/47550988866/job/145770431233), a dispatched build on `ubuntu-24.04` with the default, spent 57 s in it: its Post step's `docker buildx rm` ran from 18:10:20.68Z to 18:11:18.05Z.
With `cleanup: false` the builder goes with the runner.

## Why build metadata omits the event payload

`provenance: false` only stops the attestation attaching to the pushed image.
The build action unconditionally logs buildx's `--metadata-file` content (`##[group]Metadata`).
At its `"min"` default, the `buildx.build.provenance` key still carries this job's full GitHub Actions event context.
That includes the whole event payload, the head commit's message among it.
Run 37187574912 confirmed the metadata logging even with `provenance: false` and `DOCKER_BUILD_SUMMARY` unset.

`BUILDX_METADATA_PROVENANCE=disabled` drops that key from the metadata file entirely.
`DOCKER_BUILD_SUMMARY=false` also drops the separate build-summary artifact and page.

## Why only main writes the layer cache

The layer cache is the GitHub Actions cache under the image's own `worker-image` scope.
The Envoy listener's build (`release-envoy-listener.yaml`, the default scope) therefore never replaces its index.
Every build reads it, but only a build on main writes it.
`release.yaml` calls this workflow on main pushes.
Off main, `cache-to` is empty, which passes no `--cache-to`.

A branch's build, a dispatch of worker-image.yaml off main, reads the entries main wrote and writes none.
GitHub never lets a main run restore another branch's entries, so neither can put a layer into the attested release build.
This keeps trusted and untrusted builds from sharing cache writes (BuildKit advisory GHSA-f2v9-hprr-32q3).
Entries off main take room too.
On 2026-10-27 the Actions cache held 10.80 GB of pull-request-scope buildkit entries.

`mode=min` exports only the final image's layers, not every intermediate stage's.
On 2026-10-28 main alone held 10.44 GB, 5.97 GB of it buildkit blobs, mostly this build's `mode=max` export.
That exceeded the repository's limit, so main evicted its own entries.
The Envoy listener measured 136.8 MB a run with `mode=min` against 1.6 GB with `mode=max`.
`ignore-error=true` keeps a failed cache export from failing the build that pushed the image a release pins, since the cache only saves time.

## The image target beside the build

The image target `//packages/daemon:worker_image` tests the archive of
`//packages/daemon:worker_image_archive`, which builds the Dockerfile the build step builds, for
the same platform, from one context tar (`//packages/daemon:worker_image_context`), so the change
that reached it is the one a release build builds. It differs from the build step in its build
values ([their section](#why-the-image-targets-build-values-are-fixed)) and in its builder
([its section](#why-the-build-makes-its-own-network-less-builder)). worker-image.yaml's build step
stays the image's published build, whose provenance, metadata and cache settings guard what a
release pins.

## Why the image target's build values are fixed

The Dockerfile's go stage links `LEGION_REVISION` and `LEGION_CONTRACT_ORDER` into `legion`, its
last stage writes the revision into two `build-commit` files, and its probe checks `legion version`
against both values. A commit among the build's values would put the commit in the archive's
action key, and every commit would build the image again. So
`//packages/daemon:worker_image_archive` builds with fixed values:

- `LEGION_REVISION` is 40 zeros: 40 hex digits, so the `build-commit` branch and every version
  check run as they do for a real commit.
- `LEGION_CONTRACT_ORDER` is `v1:` and the ids of the tree's contract entries in id order,
  comma-separated. `//packages/daemon:worker_image_contract_order` (`packages/daemon/contract_order.bzl`)
  writes it from the names of `packages/daemon/internal/api/contract_*.go`, test files left out,
  and fails on a file of that glob whose name is no entry's (`contract_<14 digits>_<slug>.go`, the
  form `scripts/daemon-contract-order.sh` reads). The daemon takes any order of exactly the entries
  it was built with and refuses any other set (`entryOrder`,
  `packages/daemon/internal/api/contracts.go`), so the build checks the entry set a release
  checks, and it reads no git history.
- `PI_LEGION_VERSION` and `PI_ENVOY_VERSION` are empty, as worker-image.yaml's build gets them
  outside a release, so the build keeps each plugin manifest's own version.
- `CLAUDE_ENVOY_SKILLS` is the skill names ([their section](#why-the-build-writes-claude-envoys-skill-links)).
- `SOURCE_DATE_EPOCH` is 0, and the OCI exporter's `rewrite-timestamp=true` clamps every layer
  file's mtime to it.

So the action key changes only when a byte the build reads changes. Each real value is still
checked where it decides what ships: the merge order by daemon-go's stamped merge-order unit,
`//packages/daemon/internal/api:api_merge_order_test`, which links the order
`scripts/daemon-contract-order.sh` reads from HEAD's history (`bazel/go/contract-order-status.sh`);
and both values by the release build, whose build step keeps the built commit and its merge order
([the contract-order step's section](#why-the-contract-order-step-keeps-its-pre-cutover-branch))
and runs the Dockerfile's `legion version` checks on them.

Before, the target's wrapper, `packages/daemon/worker-image.sh`, gave the build HEAD and its merge
order, so each leg that ran it fetched HEAD's whole history, and Bazel never served its result:
the target was tagged `requires-network`, and every commit made another build.

## Why the build makes its own network-less builder

`build-oci-archive` (`tools/oci/cmd/build-oci-archive`), which the `OciArchive` action of
`bazel/oci/defs.bzl` runs, uses neither the runner's default builder nor the one a leg sets up.
For each build it checks that the pinned BuildKit image (`BUILDKIT_IMAGE` in `bazel/oci/defs.bzl`,
the mirror of the `moby/buildkit:buildx-stable-1` row of `.github/ci-images.yaml`, which
`.github/scripts/check-ci-images.sh` holds it to) is in the runner's Docker, and fails naming
`docker pull <ref>` when it is not, pulling nothing. It creates a `docker-container` builder from
that image with `--driver-opt network=none`, checks that the builder's container has the network
mode `none` and that image, builds with `--network=none`, and removes the builder when the build
ends, whatever its result. So a cached archive is valid for each input that is not in its key:

- Network: the builder has no network, so BuildKit can neither pull an image or a frontend nor
  fetch an `ADD` source, and no `RUN` reaches a network, whatever its `--network` flag says. Every
  byte that comes into the build is a declared input or comes from the BuildKit image, which its
  digest pins. The action refuses a Dockerfile whose leading directives name a `syntax`.
- BuildKit: the Dockerfile frontend and the OCI exporter are in the pinned image, whose digest is
  in the key.
- Docker server: the `docker-container` driver uses the daemon only to run the BuildKit
  container; the daemon runs no build step and writes no layer.
- buildx client: it sends the contexts and reads back the exporter's tar. The unpacked context
  has no `.dockerignore` at its root, so the client filters nothing, and the build turns off
  provenance and SBOM attestations by its own flags.
- Modes: the context tar's headers carry each file's mode, so a change to a file's mode alone
  changes the tar and the archive's key. The `OciContext` action that writes the tar is tagged
  `no-cache`: Bazel 8.9.0 keys no source mode (a remote action key marks every input
  executable, MerkleTree.java:398-405), so a cached `OciContext` would serve the old tar after a
  mode-only change. `no-cache` does not reach Bazel's local action cache, so a warm local output
  base keeps the old tar until a content edit or a `bazel clean`; a CI job starts from a fresh
  output base and always reads the modes. `//bazel/oci:context_modes_test` builds a context of a
  0644 and a 0755 file and reads both modes from the archive's layer.
- Kernel and CPU: a `RUN` runs on the host kernel, as every Bazel action does, and no Bazel action
  keys its kernel. Another kernel gives an archive equally valid for these inputs, though not
  always byte for byte the same.
- Time and commit: fixed ([the build values](#why-the-image-targets-build-values-are-fixed)).
- Host paths: used only to reach docker and to hold temporary files; the action's environment is
  empty.

A failed build uploads no result, so a broken recipe is never served as a pass, and bazel-remote
serves an action result only when it holds every output blob the result names.

## Why the image has a GitHub attestation

The `attest` job stores a GitHub artifact attestation only of a digest the same run built and pushed.
A branch dispatch publishes its commit's `sha-` tag too, where no tag exists yet, and a branch can edit this workflow.
A tag alone therefore cannot say which run published an image.
The attestation's Sigstore certificate carries this workflow file's identity, ref and commit and the calling run's repository, ref and commit.
Those come from the run's OIDC token, which no workflow edit can change.
The `gh attestation verify` command in `docs/kubernetes.md`, "Pin by digest, never by tag", accepts only a digest this repository's main attested.

A branch's attestation names the branch, so that command refuses it.
Consumers name this workflow file in that command, so moving the attestation to another workflow breaks every one of them.
No run of ci.yaml pushes an image, so none of them reaches this job.
The [permissions section](#why-the-workflow-declares-these-permissions) covers a branch's dispatch.
This statement is GitHub's, separate from the BuildKit provenance the build job keeps off with `provenance: false`.

The job attests this run's own build or, in an attest-only call, the digest `attest_digest` names, which the caller must have built and pushed earlier in the same run.
A build-only call (`skip_attest`) and a call that kept an image skip it.
Any repository can call this public reusable workflow with any `attest_digest`.
Such an attestation names the caller's repository as its source and is stored there.
The verification command refuses it through `--repo cybermonklabs/legion`, `--cert-identity …/worker-image.yaml@refs/heads/main` and `--source-ref refs/heads/main`.
`release.yaml`'s own attest-only call attests only the digest its build-only call built and pushed in the same run; it sets `skip_attest` when that call's `kept` output is `true`.
`!cancelled()` lets it run past the build job an attest-only call skips.

The subject's repository is the build job's `image` output, derived with `.github/scripts/repo-paths.sh`.
The `attest` job holds `id-token` and `attestations: write`, so it runs no script of its own to derive the repository.
In an attest-only call the build job skipped and has no output.
The caller passes the `image` its earlier build call reported, and that value wins here.
The job `.github/workflows/release.yaml#worker_image_attest` passes `needs.worker_image.outputs.image`.

## Why a kind proof dispatches the build of its own head first

Hosted proofs that read their checkout's own worker image use ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD>, which `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_worker_image` reads by digest.
Their rows in .github/e2e-scripts.json carry `"head_worker_image": true`.
The script scan in .github/scripts/select-e2e-proofs.test.sh finds those calls and wrapper scripts, requires the flag on their hosted rows, and checks the real selector's output for every hosted row.

No pull request publishes that image now.
ci.yaml builds the image target and pushes nothing ([its section](#why-the-ci-build-pushes-and-attests-nothing)).
A branch commit may have no published `sha-` tag.
The e2e run of a kind proof makes sure a build of its own commit runs, whether or not the tag exists: it waits on a dispatched build of that commit that is queued, in progress or has succeeded, and dispatches one when there is none.
When the select job writes head_worker_image=true, the `.github/workflows/e2e.yaml#head-worker-image` job runs `.github/scripts/dispatch-worker-image.sh`, which reads worker-image.yaml's dispatched runs of the run's commit (`github.sha`), dispatches worker-image.yaml on the run's branch (`github.ref_name`) when none of them can be reused, and waits for the success of the `build` job of the run it took.
That job builds the image, runs `legion probe-image` on it and pushes its tag, or keeps the image the tag already names, which the build that pushed it probed ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
The script does not wait for the run's `attest` job, which gives the proof nothing it reads: the proof reads the `sha-` tag by digest and verifies no attestation.
While the run's jobs list a `build` job that has not started, that job waits in its commit's build group or for a runner, and a run of `$SHA` listed completed with success, or the success of the `build` job of the oldest other run of `$SHA` queued or in progress that the script has not waited on, ends the wait with success too, as the end of this section says.
The proof job's `if:` is `!cancelled() && needs.select.result == 'success' && (needs.head-worker-image.result == 'success' || needs.head-worker-image.result == 'skipped')`.
Every other proof skips that job and runs as it did, and a failure or a cancellation of that job holds the kind proof back, so it never starts on an image that no successful `build` job of its commit built.

Only a row that is `dispatch_only` may carry the key, and the selector refuses it on any other row.
A label run checks out a pull request's merge commit and the nightly main's head, and neither is a branch to dispatch the build on.

Before it dispatches, the script reads worker-image.yaml's runs with `event=workflow_dispatch` and `head_sha=$SHA`, every page (`--paginate`, `per_page=100`), through `.github/scripts/gh-read.sh#gh_read`.
Before selecting a reusable run, `.github/scripts/workflow-run-pages.jq` checks that every page gives the same nonnegative integer `total_count`, that the distinct run IDs account for that count, and that no ID occurs twice.
It refuses a count of 1,000 or more, GitHub's cap for a filtered workflow-run list, even when every returned row has a different ID.
The worker-image script waits on one of the listed runs that completed with success, else on the oldest that is queued or in progress, and dispatches nothing.
A run of `$SHA` that ended any other way is not reused, since the run whose `build` job the proof waits for must also end in success, and the script dispatches a new build once, as below.
It prints which case it took, the reused run's id and URL or the dispatched run's, so the e2e log names the build the proof waited on.
When GitHub refuses every read of that list, the script cannot tell whether a build of `$SHA` already runs, and exits 1 without dispatching.
An incomplete, capped or otherwise invalid list fails with its reason, without a retry or dispatch.
In particular, an omitted build of `$SHA` is not evidence that the build must be dispatched again on a branch whose head may have moved.

Only a run of `$SHA` itself can stand in for the build.
A build pushes the `sha-` tag of the commit it checked out, and the proof reads the tag of its own commit, so a run of any other commit, an older head of the branch or main's, builds an image the proof never reads.
The list query names `$SHA` as its `head_sha`, and the run's `head_sha` check below holds a reused run, and one the script moves to after a cancelled build, to `$SHA` as it holds a dispatched one.
A success the list names after the script has taken its run, and the success of the holder's `build` job (the end of this section), are taken on the list query's `head_sha=$SHA` filter alone, since no read of that run follows them.

Two proofs at one head dispatched within the same few seconds can both find no run and both dispatch a build.
[`scripts/e2e/docs/issue-pod-start-kind.md`](../../scripts/e2e/docs/issue-pod-start-kind.md) therefore dispatches the second proof at a head only once the first e2e run's `head-worker-image` job has printed its build run, which the second then finds and waits on.

The dispatch is one POST to the workflow's dispatches route with `return_run_details=true`.
GitHub answers it with the id of the run it started (GitHub's changelog, "Workflow dispatch API now returns run IDs", 2026-02-19), so after a dispatch the script reads the run it started rather than look for it in a list.
The POST goes through `.github/scripts/gh-read.sh#gh_wait_reset` once, as the dispatch of ci.yaml in `.github/workflows/main-bypass-check.yaml#bypass-check` does.
That helper waits out a spent API budget and never repeats a call GitHub answered.
A retry ladder would send the POST again after a refusal, and a dispatch GitHub took but whose answer was lost would then start a second build.
So when the POST fails, the script cannot confirm the dispatch: GitHub may have taken it and lost its answer.
The script passes gh's error on, says that it cannot confirm the dispatch, and exits 1.
Each read of the run, like each read of the list, goes through `.github/scripts/gh-read.sh#gh_read`, whose ladder reads it again after a refusal such as a 502.

The run's `head_sha` is checked at its first read, the reused run's as the dispatched run's.
The dispatch builds the branch's head at the moment GitHub takes it, and a push to the branch after the e2e run started makes that another commit than the proof checks out (`github.sha`).
The script then fails, naming both commits, and the remedy is a new dispatch of e2e.yaml at the new head.
The dispatched run is left to build the new head.

A dispatch made with a job's GITHUB_TOKEN starts a run, unlike most events that token causes (docs.github.com, "Triggering a workflow from a workflow").
`actions: write` is the scope the dispatch needs, and only this job holds it.
It runs one script of the branch's `.github/scripts` and builds and runs nothing else.
That script reads nothing of the tree outside `.github/scripts`, so a sparse checkout of `.github` is the whole checkout the job needs.
The proof job runs the branch's scripts, the binaries it builds and a kind cluster, so it keeps the workflow's `contents: read`, names no token in any step, and its checkout persists none.

The step's limit is 42 minutes, set while the script waited for the whole run: worker-image.yaml's build job allows 30 and its attest job 10, which left 2 for runners when both jobs ran to their limits.
The script now waits for the build job alone, so the limit leaves 12 for runners.
A reused run was dispatched before the step started, so waiting on it takes no longer than waiting on a run the step dispatches.
The dispatch that captured .github/scripts/testdata/dispatch-worker-image, run 47550988866, had completed when it was read 19 minutes after it was dispatched (17:59Z and 18:18Z on 2026-12-05).
The job's 45 minutes add the checkout's 3.
The job runs on ubuntu-24.04-arm, as the select job does, since it builds nothing and waits on GitHub's API.

The build job's concurrency group is the built commit ([above](#why-the-build-is-grouped-by-commit-and-never-cancelled)), so a dispatch at a commit another run is building waits for that build.
A kind proof dispatched on main is such a dispatch beside `release.yaml`'s build of main's head, and that section says how the two end.

That wait can outlast the step's limit, and the run that holds the group completes only after its `attest` job, so the script does not wait for that run to complete.
Once the run's jobs list a `build` job that has not started, the script reads the list of runs again: a run of `$SHA` there completed with success ends the wait, and else the script takes the holder, the oldest one there queued or in progress that it has not waited on, since a successful `build` job of `$SHA` built or kept its image.
The holder's build need not hold the group: a `build` job queued for a runner holds its commit's group, so when the script's own run is the oldest live run of `$SHA`, its own build holds the group while it waits for a runner, and the holder's waits behind it.
From the next round the script reads the holder's jobs instead of the list, and the success of the holder's `build` job ends the wait with success, whatever the holder's own status, naming the holder and the job.
That job's end without success, or jobs that list no `build` job, send the script back to the list.
While the run's jobs list no `build` job, none waits in the group yet, and the script reads the run alone, to tell whether it ended.
So each round reads the run's jobs and at most one more, the run, the list or the holder's jobs, except a round that reads the `build` job completed cancelled: that round reads the list again up to `MOVE_READS` times, `WAIT_SECONDS` apart, then the run it moves to once, if it moves to one.

