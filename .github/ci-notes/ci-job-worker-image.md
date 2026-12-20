# Notes for the worker image's build

The derivations and the history of `.github/workflows/worker-image.yaml`, of the image target
`//packages/daemon:worker_image` that CI builds, and of the `.github/workflows/e2e.yaml#head-worker-image`
job, which dispatches that workflow, each of which points into this file. Each `# why:` line of
those names the section below that holds the derivation or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Where CI builds the worker image

CI builds packages/daemon/docker/worker.Dockerfile through its Bazel target,
`//packages/daemon:worker_image`, which builds that file with `docker buildx build` for linux/amd64 with the
four build arguments and no push, tagged `x86_64` and `merge-group-placement`.
It is also tagged `requires-network` (and `no-sandbox`), which makes it `external`, so Bazel never serves its result from the cache.
A `test-x86_64` leg builds it in every merge group, train and daily run, and on a dispatch of `main` or of `test-x86_64`, whatever the change, and never on a pull request.
This is a placement, not a measured `slow` test: the worker build and the real-cluster sandbox rigs that need a head-built image keep their merge-group and daily placement.
The [selection rules](ci-job-targets.md#slow-tests-and-placements) tell placements from slow tests.
The Dockerfile's last step runs `legion probe-image` on the image it built, so a build that ends is a probed image.
ci.yaml no longer calls worker-image.yaml: that workflow is the publishing build, which
`release.yaml` calls on a push to main and a dispatch of worker-image.yaml runs on any branch, and
neither ci.yaml route pushes or attests an image.
Its image target, `//packages/daemon:worker_image`, is tagged `merge-group-placement`, so the graph
runs it on every route but a pull request: a merge group, the merge bot's staging push and the daily
full run.

The final probe runs the image's own `legion`, both Oh My Pi plugins and the Claude lane.
A change that breaks any of them fails the leg that built it, and with it ci-ok, before it merges.
Before the final probe, a runtime-stage RUN invokes `packages/daemon/docker/legion-carry-check/check.sh` by bind mount.
It runs the image's `legion-carry` from PATH on a branch that edits a Markdown section and a text file before main splits the Markdown file and renames the text file.
It checks exit 0, the two merge parents, the edits at their new paths, the renamed source's absence, and every other path against main byte for byte, including the split source's skeleton.
The script and its fixture do not ship, and its scratch repository and caches are removed on every exit.
`.github/scripts/check-image-trigger-paths.sh` fails when the image target's data miss a file the build reads.

Main's published image comes from `release.yaml`'s call of worker-image.yaml, which builds and probes the image or keeps the image its commit's tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).

## Why the image target leaves out daemon test files and testdata

The image target `//packages/daemon:worker_image` holds packages/daemon, packages/envoy and packages/pi-legion by their `context_tree` aggregates, and packages/contracts and the tools packages `legion-carry` builds from by their `context_files` filegroups.
`bazel/tree-aggregates.sh` writes the aggregates, and the Go macros of `bazel/go/defs.bzl` declare each Go package's `context_files`.
A package's `context_files` is every file of it but its Go test files and its testdata (`CONTEXT_EXCLUDED`: `**/*_test.go`, `**/testdata/**`).
So a change to only daemon or tools Go test files, or only files under a directory named `testdata`, reaches no data of the image target, and no leg builds the image for it.
The root `.dockerignore` drops the same kinds of file from the build's context.
Its lines `packages/daemon/**/*_test.go` and `tools/**/*_test.go` stand beside Envoy's `packages/envoy/**/*_test.go`, and its line `**/testdata/**` drops every testdata directory.
The image target's data then leave out what the context lacks of those two kinds.
The contracts context also excludes the two generated OpenAPI documents and two generated TypeScript modules.
The worker image generates them from the committed schema entries in its plugin stage before packing.

The reads below found no image build from the root context that reads either kind of file.
The worker Dockerfile's go-build and go stages build `./cmd/legion`, Envoy's `./cmd/cipher` and tools' `./moves/cmd/legion-carry`, its go-deps stage compiles the packages of those three closures outside the workspace's own modules, its go-notices stage runs go-licenses over the same three, and no stage runs `go test` or `go vet`.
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

## Why the worker image reads the tools module

`legion-carry` is a separate executable of the tools module, not a package the daemon links.
The root `go.work` uses `./tools` beside the daemon and Envoy modules, so the image builds it in the same workspace as `legion` and `agent-secrets`.
The go-modules stage copies `tools/go.mod` and `tools/go.sum` and drops only `./packages/envoy/infra` from its copy of `go.work`.
Its one `go mod download` then serves `legion-carry` too, before the stage removes the version lists and the checksum database cache.
On 2026-12-09 every requirement of `tools/go.mod` was also a requirement of `packages/daemon/go.mod` or `packages/envoy/go.mod` at the same version, so the tools module added no module to that download.
`.github/scripts/check-go-work-sum.sh` holds the root `go.work.sum` and each used module's `go.sum` to what a download needs in the root workspace and in this stage's workspace (the root `go.work` less each module that the `go work edit -dropuse` flags in this stage's RUN lines drop, which the check reads from the Dockerfile), and each module's `go.mod` to the root workspace's resolution.
The go-notices stage reads the carry's licenses in `/src/tools` under the same `go.work`, and the go stage builds it there with `CGO_ENABLED=0`.

The go-source stage copies only `tools/moves/cmd` and `tools/moves/internal` from tools.
The context excludes tools' `_test.go` files, every `testdata` directory, and `internal/testrepo` and `internal/splittest`.
Only tests import those two helper packages.
The registry, README and other tools commands are not image inputs.
The TypeScript bridge, its manifest and its lockfile remain inputs under `internal/tsbridge`.
The image target holds `//tools:go.mod`, `//tools:go.sum` and the `context_files` of `tools/moves/cmd/legion-carry` and of each of the eight `tools/moves/internal` packages the context keeps.
It holds no file of `internal/testrepo` or `internal/splittest`, so a change to only those two packages, or only to tools' Go test files or testdata, does not reach the image target.

On 2026-12-09, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C tools list -deps ./moves/cmd/legion-carry`, which reads the root `go.work`, listed 178 packages.
Its first-party closure contained the command and `internal/{carry,check,gitx,manifest,refuse,transform,tsbridge,vcs}`.
Neither `internal/testrepo` nor `internal/splittest` appeared.
The only package with embed patterns or embedded files was `internal/tsbridge`, which embeds `bridge.ts`, its `package.json` and its `bun.lock`.
No package in that closure embedded a `testdata` path.
This reading covers the carry's production imports and embeds, not every file in the tools module.

The release caller's push paths and `LEGION_VERSION_ARGS` cover the same tools inputs and exclusions.
`LEGION_VERSION_ARGS` names them so a tools-only fix releases a legion version whose pin can deliver the image.
Its `:(exclude)` pathspecs exclude tools' test files, testdata and both helper packages.
`release-push.sh` passes those pathspecs to `release-bump.sh`, which gives them to `git rev-list` and `git log` unchanged.
`.github/scripts/check-image-trigger-paths.sh` reads the Dockerfile and context to check the image target's data and the release push paths.
`.github/scripts/check-legion-release-paths.sh` reads the daemon binary's dependency closure and the module files of the root workspace, so it does not check the carry's source paths.

## The tar-build image is published before the worker pins it

`.github/tar-build/tar-build.Dockerfile` carries only the tar stage's Alpine 3.24.4 base and its apk package list.
The worker keeps source compilation, builder setup and every tar assertion, and its tar stage starts from the tar-build image's digest with no `apk add` of its own.
So the tar stage fetches no Alpine package, and the packages it builds tar with change only when the row's digest does; the stage still holds the image's `musl-dev` to `ARG MUSL_VERSION`.
Other stages are unchanged: the go-base stage still installs git with `apk add`.
`image-publish.yaml`'s `tar-build-image` job calls `.github/workflows/ci-image-build.yaml` as the browser and pgvector-textsearch jobs do, for its one registered platform, `linux/amd64`.
No test builds the recipe: `//.github/scripts:check_ci_images_package` (rule 10 of `.github/scripts/check-ci-images.sh`) refuses a tree whose recipe hash differs from the label of the image at the row's digest, so a change to the recipe lands only with the digest of an image built from it.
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

The image target builds the run's commit into the runner's builder and stops there: the
Dockerfile's last step has run `legion probe-image` on the image by then, and the target passes
buildx no push. A merge group's commit is the one main gets when the group merges: the queue lands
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

A build that publishes takes the `concurrency` `group: worker-image-${{ github.sha }}` with
`cancel-in-progress: false`: one group per built commit. A run of one commit shares no group with
another commit's, so a pending run of one commit never drops another's, and no run cancels a build
that has started. A build of the same commit that is still pending is cancelled, though, when the
next one is queued, and `.github/scripts/dispatch-worker-image.sh` then takes instead a
successful dispatched run of the commit, else the oldest one still queued or running.
While each pull request called the file, its builds shared one group per pull request
number, with cancel-in-progress on pull_request, so a newer head's build cancelled an older
head's; no pull request calls the file now.

A build with `publish: false` and no `cache_export`, a probe, takes a group of its own, `worker-image-probe-${{ github.run_id }}`, with the same `cancel-in-progress: false`.
A cache export (`cache_export: true`, which worker-image-cache.yaml passes with `publish: false`) is not a probe: `cache_export` comes first in the expression, because the export pushes nothing, so it takes `worker-image-cache-${{ github.sha }}`.
A probe pushes nothing and skips the kept step, so no build of its commit needs to wait for it.
In the commit's group it would hold a release build of the same commit behind it, or take that build's pending place.
A probe's dispatch is titled `Worker Image probe` by the workflow's `run-name`, and `.github/scripts/dispatch-worker-image.sh` leaves a run of that title out: a probe that succeeded pushed no image for the kind proof to read.

Two runs of one commit do share a group: release.yaml's build on a push to main, and a publishing
dispatch of worker-image.yaml at that same commit. Such a dispatch at a commit another run is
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

The build step's layer cache is the GitHub Actions cache under the image's own `worker-image` scope.
The Envoy listener's build (`release-envoy-listener.yaml`, the default scope) therefore never replaces its index.
Every build of this workflow reads it, but only a build on main writes it.
`release.yaml` and worker-image-cache.yaml call this workflow on main pushes.
Off main, the `cache-to` expression is empty, which passes no `--cache-to`.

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

A second cache, every stage's layers (`mode=max`) in a registry, is written by a workflow of its own on main, worker-image-cache.yaml ([its section](#why-a-workflow-of-its-own-writes-the-registry-cache)), at the digest its build saves ([that section](#why-the-image-target-reads-only-a-digest-main-saved)).
The image target reads it ([its section](#why-the-image-target-reads-mains-layer-cache)); the release's build reads only the Actions cache ([its section](#why-the-release-reads-only-the-actions-cache)), and the export reads no cache ([its section](#why-the-export-reads-no-cache)).

## The image target beside the build

The image target `//packages/daemon:worker_image` runs the same build as the build step (the
context, the Dockerfile, the platform, the four build arguments) with no output, and its data hold
every file the build copies, so the change that reached it is the one a release build builds.
worker-image.yaml runs no Bazel: its build step stays the image's published build, whose
provenance, metadata and cache settings guard what a release pins. The target reads the registry
cache that worker-image-cache.yaml writes on main, at the digest its build saved, and
writes none.

## Why the image target reads main's layer cache

Without a cache source the target ran every step in every merge group.
In the merge group of run 49956000510 its build ran all 199 steps, none of them cached, and Bazel timed the target at 738 s; it took 679, 647 and 571 s in runs 49956005393, 49940964109 and 49934986365.
Its longest steps in that log were the tar stage's source build and test suite (547.5 s), the go stage (477.4 s), gopls (404.9 s), runtime-base's packages (353.0 s), go-licenses (231.6 s), textsearch-build's packages and build (223.8 s and 71.8 s) and the module download (183.8 s), each in a stage whose inputs change with a pin or a module file.

A cache of the final image's layers alone does not serve those stages.
[Job 154036263279 of run 49971799417](https://github.com/cybermonklabs/legion/actions/runs/49971799417/job/154036263279), a release build on main reading the `mode=min` Actions cache on 2026-12-17, served 101 of its 201 steps and still ran the module download (38.3 s), go-licenses (38.4 s), the plugin stage's workspace install (24.3 s) and the go stage (172.0 s).
So a build on main of its own, worker-image-cache.yaml's, writes every stage's layers (`mode=max`) to `ghcr.io/cybermonklabs/legion/worker-image-cache` under the tag `main`, and the target reads that export at the digest the build saved ([the next section](#why-the-image-target-reads-only-a-digest-main-saved)), never by the tag.
The registry and not the Actions cache holds it, because a `mode=max` export there takes room the other caches need: at 2026-12-17T08:04:11Z the repository's Actions cache held 44,267,715,456 bytes in 1,049 entries against its 50 GB limit (`gh api repos/cybermonklabs/legion/actions/cache/usage`; [the cache footprint](ci-caches.md#the-cache-footprint-on-main-and-the-storage-limit)), and past the limit GitHub evicts the entries read least recently.
The package is public, so the target pulls it with no login and needs no token: no credential reaches the test leg.

BuildKit keys each step by its instruction, its parent's key and the content of each file it copies or binds, so a step whose key the cache holds is served, and a changed step and every step after it run.
So a change in the repository cannot ride a cache hit: the change that breaks a stage changes its key, and so does every build argument.
An input that is not pinned can change upstream with no change of key, and a hit then serves what the cache last fetched: the intermediate stages' `apt-get install`s with no versions (plugin-deps, tools, toolchain and textsearch-build, Debian's and PGDG's packages), go-base's `apk add git`, the notices stage's LICENSE texts and HEAD checks, fetched from raw.githubusercontent.com by tag with no checksum, and webkit-check's Playwright WebKit download, by revision; runtime-base's `apt-get install` is a layer of the final image, which the Actions cache already served to every build before the registry cache.
The cache export builds every stage from upstream on each push to main that the release's paths name, so it shows such a drift there first, while merge groups pass on the last good export; a hit is at most as old as the export that served it.
The go stage links the run's commit, so its binaries differ on every commit, and every runtime step from their copy on runs again, the final probe among them.
A cache whose import fails (a missing or private package, a digest the registry no longer holds, a 403 or a 404) makes BuildKit print the import's error and run every step, without failing the build (moby/buildkit v0.33.1, `solver/llbsolver/bridge.go`, lines 114-133 and 329-341).
A layer that fails to download after the import succeeded fails the build: a step that misses and needs a cached input's layer pulls it then, and that error fails the step (`solver/llbsolver/ops/exec.go` line 213, `solver/jobs.go` lines 1078-1123, `solver/edge.go` lines 700-706).
Every FROM image and the BuildKit image already come from ghcr.io, so an outage of ghcr failed this target before the cache too; the cache adds a ghcr failure that starts after the import.

Only main writes the export: `cache-to` is empty off main, as for the Actions cache, and its digest comes only from main's own Actions cache scope, which only runs of main write.

## Why a workflow of its own writes the registry cache

worker-image-cache.yaml calls worker-image.yaml with `cache_export: true` on each push to main that release.yaml's paths name, the paths that hold every file the image builds from.
That call builds the image with the image target's build arguments: the commit, its contract order, and both plugin versions empty, as packages/daemon/worker-image.sh passes them in a merge group.
It exports every stage's layers to the registry cache, saves the export's digest, pushes no image and attests nothing; its build groups apart from the release's build (`worker-image-cache-<commit>`), so neither waits for the other.
It is a workflow of its own, not a job of the release run: release.yaml's runs share one concurrency group (`release-<ref>`) that waits for a run to end, so a job of the release run, needed by none, still held the next push's release pending until the export ended, and its failure turned the release run red (a `uses:` job takes no `continue-on-error`).
Its own group (`worker-image-cache-<ref>`) lets a newer push replace a pending export while a running one finishes; a slow or failed export delays or fails no release, and the readers then read the digest an earlier export saved.

The export first ran inside the release's build step, where it cost about 7 minutes on every run on the release's path and could not fail cleanly.
In [the scratch writer](https://github.com/cybermonklabs/legion/actions/runs/50054015344/job/154307457787), built as main's build is (the `type=gha` cache source, a release's plugin versions), `exporting cache to registry` took 413.1 s: 332.8 s to prepare the layers and 80.3 s to send them, in a job of 18.5 minutes.
`worker_image / build` took 7.2 minutes in release run 49971799417, 23 minutes inside the job's 30-minute timeout, and `worker_image_attest` and `worker_image_release` wait for it.
`ignore-error=true` covers a failed export, not a slow one: a slow registry could have run the release's build past its timeout.
The release's build also links the plugin versions that `legion_build` resolved, which the plugin stage declares as build arguments, so an export of that build missed in the target's plugin stage and in every runtime COPY of /out/pi-*; the call's empty versions are the target's.
The release's build keeps its own cache: it writes only the `mode=min` Actions cache, and it reads only that ([the next section](#why-the-release-reads-only-the-actions-cache)).

## Why the release reads only the Actions cache

Since the go stage was split, its dependency download (go-deps) and its build of the tools (go-build) are builder stages, which the `mode=min` Actions cache does not hold, so every release build runs them cold: about 4 minutes in the writer job 154307457787 (12:40:00Z to 12:46:33Z), against 172 s for the single go stage before the split.
Reading the registry cache too would serve those stages, and it costs more than it saves, whichever cache the export reads.
When two caches hold a record for the same step, BuildKit takes the newest (moby/buildkit v0.33.1, `solver/exporter.go` lines 315-338, `solver/combinedcache.go` lines 116-146).
The export reads no cache ([the next section](#why-the-export-reads-no-cache)), so its records are newer than the Actions cache's, and a release reading both would take the export's fresh copy of nearly every final layer: a new layer for each step before `COPY --from=go`, with new bytes for the same inputs.
Consecutive release images share 44 of their 58 layers, 1.98 of 2.10 GB, so each node would pull about 2 GB again on every release.
The 4 minutes are spent once per release, outside the merge path, and the release keeps the layers it shared.

## Why the export reads no cache

A stage a cache serves puts no layers of its own into a `mode=max` export: BuildKit exports the layers of the records it holds, and the `mode=min` Actions cache holds only the final image's layers, so a builder stage marked CACHED from it has none to export.
An export that read the Actions cache was tried: its writer (run 50425588314, 2026-12-19) marked tar's steps CACHED from it and exported `sha256:fe6fc252…`.
The control's row D (run [50435700799](https://github.com/cybermonklabs/legion/actions/runs/50435700799), leg `test-x86_64 (4)`, job 155622626741) changed a comment in tar-check.sh, imported that export behind a proxy no one serves, and still ran `[tools 2/5]` (apt: `Unable to locate package curl`) and `[tar 3/7]` (curl to musl.libc.org through the proxy), so `worker_image` failed in 68.5 s.
So the export reads no cache and builds every stage from upstream, each push to main that the release's paths name: every stage the image target can miss in is in the export, with its layers.

## Why the image target reads only a digest main saved

The tag `main` names the manifest pushed under it last, and any workflow that holds `packages: write` can push it.
That permission is the repository's, not a branch's: a branch can dispatch worker-image.yaml on itself, which runs the branch's copy, or add or edit a workflow with an `on: push` trigger that declares `packages: write`.
Read by its tag, the cache could serve a merge group's target a layer that an unmerged branch built.
So the target reads the export at one digest, which only a run of main's own workflow files can hand it, and never the tag.

The cache build on main takes the digest from BuildKit, not from the tag.
BuildKit's registry cache exporter returns the descriptor of the manifest it pushed under the key `cache.manifest` (moby/buildkit v0.33.1, the builder's version: `cache/remotecache/export.go`, `contentCacheExporter.Finalize`, lines 259-280), and the solver copies every `cache.` key into the build's response (`solver/llbsolver/solver.go`, lines 449-453).
The GitHub Actions cache exporter returns none (`cache/remotecache/gha/gha.go`), so the key is the registry export's alone.
buildx writes the response to its metadata file, which build-push-action gives as its `metadata` output: the scratch writer of 2026-12-17 printed `"cache.manifest": "{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"sha256:a9f4ebfc0481c0e1911ed5e35ad595456570e2e8227b57ae9936d96496054ec9\",\"size\":67068}"`, the digest of its log line `writing cache image manifest sha256:a9f4ebfc…`.
It is the digest of the bytes the build pushed, so a push under the tag after the build's cannot change it.

The step "Record the registry cache's digest" writes that digest to a file, and actions/cache/save saves it under the key `worker-image-cache-digest-<commit>`, on main only, into main's cache scope.
GitHub lets only `push`, `workflow_dispatch`, `repository_dispatch`, `delete`, `registry_package`, `page_build` and `schedule` runs create entries there; a `pull_request_target`, `issue_comment` or `workflow_run` run that resolves to the default branch can only read them unless it declares a write-capable `cache-mode` ([GitHub's dependency caching reference](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching#cache-access-for-low-trust-workflow-triggers)).
A run on main of any trigger runs main's own copy of its workflow file, and main changes only through the merge queue.
This repository's workflows have no `repository_dispatch`, `delete`, `registry_package` or `page_build` trigger, and every `cache-mode` they declare is `none`, so private-names.yaml (`pull_request_target`), image-candidate.yaml and quality-report-post.yaml (`workflow_run`) write nothing there.
A branch's run saves into its own branch's scope, which no other ref restores.

Every `test-x86_64` leg that runs a test runs the action `.github/actions/worker-image-cache`, which restores the key `worker-image-cache-digest` with the restore key `worker-image-cache-digest-`, so it takes the newest entry of the family.
The entry is one line, so a leg restores it with no gate on its part, which ci-leg.sh and its tests would have to carry.
A restore looks in the run's own ref first and then in main's.
A merge group's ref, the merge bot's staging ref and main hold only entries their own runs saved, from the tree the run tests, and no workflow saves this family off main, so a merge group reads main's.
The action's second step passes the file on as WORKER_IMAGE_CACHE_DIGEST only if it is one sha256 digest, and the target inherits it.
The wrapper, packages/daemon/worker-image.sh, appends `--cache-from type=registry,ref=ghcr.io/<GITHUB_REPOSITORY>/worker-image-cache@<digest>` to the build: the target inherits GITHUB_REPOSITORY, and the build on main writes `ghcr.io/<github.repository>/worker-image-cache`, so both take the cache repository from the repository's own name.
The registry serves a manifest by its digest alone, and the manifest names the cache's config and every layer by digest, so the digest fixes every byte the build can read.

With no entry (none saved yet, or one GitHub evicted after 7 days unread) or a malformed one, the wrapper adds no cache source, prints one line saying why, and every step builds.
A digest the registry no longer holds makes BuildKit print the import's error and build every step.
An entry that no newer build of main replaced names an older export of main, whose steps still serve where their inputs did not change.

An attestation of the digest would close the same gap: the attest job could sign it, and the leg could check it with `gh attestation verify` against worker-image.yaml at `refs/heads/main`.
That puts Sigstore's verification, its trusted root, and a token or a bundle in the registry into a Bazel test.
The cache entry takes one save step on main, one restore step in the leg and no credential in the leg, and a reviewer checks it against GitHub's scope rules above.

## Why the Go build is three cached stages

The go stage links `LEGION_REVISION`, which differs on every commit, so a cache that served it nothing still compiled every package on every commit.
At main 9dad594168d9 that was 1,471 packages outside the workspace's own modules, the standard library's among them, and the 133 workspace packages of `./cmd/legion`.
goimage-job timed the go stage's three builds outside Docker on 2026-12-17, at that commit, in two build pods of 4 CPUs each.
A build with an empty `GOCACHE` took 228.5, 218.7 and 180.1 s.
The dependency packages alone took 165.0 and 120.6 s and left a 1,196,950 KiB cache.
With that cache in place the three builds took 118.2, 108.8 and 47.9 s.
With those builds' own 1,180 new entries (249,446 KiB) added as well, the stamped builds took 14.3 s, the link alone.
All of them produced byte-identical binaries: a cache entry is named by the hash of every input of its action.

So the build is four stages, three of them cached; the last, the go stage, runs on every commit.
go-deps-list writes the sorted import paths of those dependency packages, from `go list -deps` of the three binaries.
go-deps copies that list onto go-modules, which holds no source of this checkout, and compiles it into Go's default cache, so a commit reruns it only when the list or a module file changes.
go-build runs the three builds without the stamp on a writable mount of go-deps' cache and keeps in `/gocache` only the entries they add, so it reruns only when a file go-source copies changes.
The go stage copies those entries into a writable mount of go-deps' cache and builds with the stamp, so it compiles nothing and links.
Of main's 150 first-parent commits to 9dad594168d9, 77 changed a Go file, `go.work` or a module file the image builds from (other than a test file, a testdata file or `packages/envoy/infra`), and 99 changed a file go-source copies, which takes `packages/daemon` whole, its `docker` directory among it, less what the `.dockerignore` drops; the other 51 link alone.

go-build takes its entries by name, comparing the files under the cache before and after its builds.
A build that reads an entry whose mtime is an hour old or more sets its mtime (go1.27.3 `src/cmd/go/internal/cache/cache.go`, `markUsed`, line 364, with `mtimeInterval` at line 348), and a file whose mtime changes in a layer is copied into that layer whole.
A cache copied into go-build's layer, rather than mounted, would put all of go-deps' cache into that layer on a build of main whose go-deps came from an older build.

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
A probe, a run titled `Worker Image probe`, is never reused or waited on: it pushed no image, and its build holds no group of the commit ([its section](#why-the-build-is-grouped-by-commit-and-never-cancelled)).
While the run's jobs list a `build` job that has not started, that job waits in its commit's build group or for a runner, and a run of `$SHA` listed completed with success, or the success of the `build` job of the oldest other run of `$SHA` queued or in progress that the script has not waited on, ends the wait with success too, as the end of this section says.
The proof job's `if:` is `!cancelled() && needs.select.result == 'success' && (needs.head-worker-image.result == 'success' || needs.head-worker-image.result == 'skipped')`.
Every other proof skips that job and runs as it did, and a failure or a cancellation of that job holds the kind proof back, so it never starts on an image that no successful `build` job of its commit built.

Only a row that is `dispatch_only` may carry the key, and the selector refuses it on any other row.
The nightly runs main's head, passes over every `dispatch_only` row and builds no worker image; main's head may have no image yet, because release.yaml's automatic builds depend on the push's paths.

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

