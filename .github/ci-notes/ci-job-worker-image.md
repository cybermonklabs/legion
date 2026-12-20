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
The worker Dockerfile's go stage builds `./cmd/legion`, Envoy's `./cmd/cipher` and tools' `./moves/cmd/legion-carry`, its go-notices stage runs go-licenses over the same three, and no stage runs `go test` or `go vet`.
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

## Why every build step has a timeout below the job's

A job that GitHub stops at its `timeout-minutes` ends cancelled, and a run that holds a cancelled job ends cancelled, even beside a failed job: in a private sandbox copy of release.yaml's image jobs (sjawhar/legion-smoke, which only its owner reads; run 49866949182), worker_image_named failed beside the stopped build and the run still ended cancelled.
A step that GitHub stops at its own `timeout-minutes` fails, its job fails with it, and the run ends failed (run 49868315418).
A step's limit also bounds its action's post step, which gets the whole limit again from its own start (runs 49874274264 and 49876654138).
GitHub does not stop a post step at the job's limit: it cancels the job 5 minutes later (run 49876654098).
.github/ci-notes/release.md, "What fails a run whose legion release names no worker image", records the release a hung build left with no image.

So every step of the build job and of the attest job has a `timeout-minutes`, as has every step of each release.yaml job that worker_image_named runs after, and of worker_image_named itself: publish, which releases legion, and worker_image_release, which names the image on it, and every build and names job, since a re-run of every job runs each of them again beside a release an earlier attempt made. Each of those jobs' limit is what its steps can spend: the sum of their limits, each action step's limit again for its post step, and 5 minutes of headroom for the job's own setup and completion.
An action with no post step is charged for one all the same, which makes the job's limit longer than it needs to be and never shorter.
A hang in a step then meets that step's limit before the job's, and the job fails rather than being cancelled; the job's limit is a backstop.
The 5 minutes are headroom measured, not a bound: over the release runs from 2026-12-06 to 2026-12-16, "Set up job" took at most 5 seconds in 179 build jobs, 8 in 177 attest jobs, 3 in 104 worker_image_release jobs and 6 in 182 publish jobs, and "Complete job" at most 18, 4, 105 and 1 seconds.
GitHub's own setup and completion are in no step's limit, so a stall there beyond that headroom, such as a slow download of the actions, can still end a job cancelled.

Each step's limit, beside it in the workflow, stops a hang and no job that finished.
From 2026-12-06 to 2026-12-16, Build and push took 5.8 minutes at the median and 16.35 at the most in 179 successful release builds, on the days the layer cache was cold, and 9.66 and 14.40 in 180 builds of dispatches of this workflow from 2026-12-11 to 2026-12-16; every other step took seconds, and the attest and worker_image_release jobs took at most 0.3 and 2.0 minutes.
In 182 publish jobs its checkout, the whole history, took 6.3 minutes at the most and has 10; an npm publish took at most 1.8 minutes, and each step that writes to GitHub's releases at most 22 seconds, and each has 5; every other publish step took at most 27 seconds and has 2, or 1 for a step that runs one shell test.
In 183 claude_envoy_build jobs its checkout took 7.2 minutes at the most and has 10, and every other step at most 24 seconds, with 5 for the dependency install and the two builds and 2 or 1 for the rest; claude_envoy_names took 0.3 minutes at the most, and each of its steps has 2.
In 182 legion_build jobs its checkout took 5.0 minutes at the most and has 10, "Build legion" 10.2 and has 20, and every other step at most 60 seconds, with 5 for a cache, setup or upload action and the changelog render and 2 or 1 for the rest; in 183 jobs each of pi_envoy_build and pi_legion_build the checkout took 6.7 minutes at the most and has 10, and every other step at most 22 seconds, with 5 for the install and the uploads and 2 or 1 for the rest; each names job took 0.2 minutes at the most, and each of its steps has 2; legion_tag's one read has 2.
The `install-changie` and `setup-bun` steps have 6 each, for the fallback a measured step never takes: .github/scripts/ci-tools.sh bounds the primary source at a minute of retries and a minute for the attempt running when it ends, and only then fetches the second source, whose bun archive is about 107 MB.
A step that writes through gh-read.sh waits out a spent API budget within its own limit (its STEP_TIMEOUT_MINUTES) and fails by name past it.
Build and push has 30 minutes, the build job's whole limit before each step had one, so it still holds the worst case packages/daemon/docker/worker.Dockerfile gives its download fallbacks, about 19 minutes for one stage's files.
GitHub stopped two builds at the job's limit in those days: one is the release .github/ci-notes/release.md records under "What fails a run whose legion release names no worker image", and the other, release run 48877922588's, was not slow: it hung in "Post Run docker/setup-buildx-action" after the image was pushed, a post step that with `cleanup: false` runs no command of its own.

`.github/workflows/e2e.yaml#head-worker-image` caps its wait for a dispatched build at the build job's limit and 12 minutes for runners ([its section](#why-a-kind-proof-dispatches-the-build-of-its-own-head-first)): a build that queues behind another dispatch of the same commit, or waits long for a runner, can outlast that cap, and GitHub then stops the step at its limit.
Its own limit is what its steps can spend, by the same sum.
release-push.test.sh computes each of those sums from the workflows and fails when a job's limit is not its sum, a step has no positive limit, or that wait is not the build job's limit plus 12 minutes.

## Why a release build refuses an empty plugin version

The `meta` step fails a release build, one on main whose caller set `legion_version`, that was given
an empty `pi_legion_version` or `pi_envoy_version`.
Those inputs are the plugin pair release.yaml's legion_build resolved and its publish checked
against npm, and the build passes each as a build argument.
packages/daemon/docker/worker.Dockerfile links the checkout's own manifest version where one is
empty, so an image built that way carries a pair no check of the release ever saw, and
worker_image_release would name it on the release.
An input lost between jobs, which GitHub reports as an empty string rather than a failure, is the
way that happens, so the build refuses it instead of building something the release's own checks
did not cover.
A dispatch, which has no such input and no `legion_version`, is no release build and builds as
before.

## Why the build is grouped by commit and never cancelled

Concurrency is job-level rather than workflow-level because this file is a called workflow.
Job-level concurrency behaves identically for its two triggers, `workflow_call` and `workflow_dispatch`.
`BUILT_SHA` is `github.sha`, the commit the build uses and the `sha-` tag names.
That is the triggering commit for `release.yaml`'s call and for a `workflow_dispatch`.

A build that publishes takes the `concurrency` `group: worker-image-${{ github.sha }}` with
`cancel-in-progress: false` and `queue: max`: one group per built commit, which release.yaml's
build and every publishing dispatch of that commit share. A run of one commit shares no group with
another commit's, so a pending run of one commit never drops another's, and no run cancels a build
that has started. GitHub keeps one running and, by default, one pending run a group, a newer run
replacing the pending one whatever cancel-in-progress says; `queue: max` keeps up to 100 pending
runs instead, in the order they began to wait (docs.github.com, "Control the concurrency of
workflows and jobs"), so no later dispatch replaces a release's build that waits; GitHub cancels a
build that arrives when 100 wait.
`.github/scripts/dispatch-worker-image.sh` takes a successful dispatched run of the commit, else
the oldest one still queued or running.
While each pull request called the file, its builds shared one group per pull request
number, with cancel-in-progress on pull_request, so a newer head's build cancelled an older
head's; no pull request calls the file now.

A build with `publish: false`, a probe, takes a group of its own, `worker-image-probe-${{ github.run_id }}`, with the same `cancel-in-progress: false`.
A probe pushes no worker image and skips the kept step, so no build of its commit needs to wait for it.
In the commit's group it would hold a release build of the same commit behind it.
A probe's dispatch is titled `Worker Image probe` by the workflow's `run-name`, and `.github/scripts/dispatch-worker-image.sh` leaves a run of that title out: a probe that succeeded pushed no image for the kind proof to read.

So two publishing builds of one commit never run at once: the later one reads the commit's `sha-` tag the
earlier one pushed ([the keep rule](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
A publishing dispatch after a release's build keeps the release's image. A release's build after a dispatch's
keeps that image only where its attestation and both labels are the release's, which a
dispatch's never are, so it builds and pushes its own, and worker_image_release points the
commit's `sha-` tag and the version tag at it. Nothing pushes the commit's tag after that, so the
commit's tag still names the digest the version tag names, the one the release's notes name.
A group per kind of build, one for releases and one for dispatches, would let a dispatch that
started before the release pushed finish after worker_image_release and move the commit's tag off
the release's image, so the two tags of one release would name two images.
With one group and the default queue of one, a second dispatch of the commit would replace a
release's build that waits behind a first, and GitHub would cancel it; `queue: max` keeps it.
The cost is a wait: a release's build waits for a dispatch of its commit that holds the group.
Two release builds of one commit cannot be pending together: release.yaml's own group runs one
release run at a time.
Of a release run's two calls only the build-only one's build enters the group: the attest-only
call's build skips on its `if:`, and a job its `if:` skips enters no job-level group.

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

Only a release's own build, and its worker_image_release, which points the tag at the image the release names, may move an existing `sha-<commit>` tag; the builds of one commit that publish wait in one group, so no dispatch builds beside a release's build and moves the tag after it ([the grouping](#why-the-build-is-grouped-by-commit-and-never-cancelled)):

- The registry holds no such tag: the run builds, probes and pushes, as before.

- A non-release run finds the tag: it reads only the digest, keeps that image and attests nothing.
  It reads no attestations, runs no `gh attestation verify` and reads no labels.
  This covers a dispatch from a branch or main, a push run with no release version, and the dispatch that `.github/workflows/e2e.yaml#head-worker-image` makes.

- A release build reads first the tag of its own version, `<image>:<release version>`, which only release.yaml's worker_image_release writes, on a digest whose attestation it verified: where the registry holds it, the build keeps that image under the same checks as the next case, whatever the commit's tag names since. A dispatch that moved the commit's tag after the release named its image therefore leaves a re-run of the release keeping the release's own image; a read of the version tag that fails another way than `not found` fails the job, as for the commit's tag.
  The `meta` step's non-empty `release_version` output marks a release build: on main with `legion_version` set, it is the version the same step writes as the version label.
  The script receives it as `RELEASE_VERSION`; every other run receives an empty value and reads no version tag.

- A release build whose version tag the registry does not hold, and that finds the commit's tag: it keeps the image only when main's attestation for this commit verifies and the image's `org.opencontainers.image.version` label equals the release's version and its `org.opencontainers.image.revision` label this commit, the two labels release.yaml's worker_image_named checks on the image the release names.
  The verify uses the consumers' terms from `docs/kubernetes.md`, "Pin by digest, never by tag", also used by `.github/workflows/release.yaml#worker_image_release`: `--repo` this repository, `--cert-identity` this workflow at `refs/heads/main`, `--source-ref refs/heads/main`, `--source-digest` `BUILT_SHA` and `--deny-self-hosted-runners`.
  Only an attempt of that release writes its version as the label on main, so a release keeps only an image that an earlier attempt of it built and attested.

- Otherwise a run that found the commit's tag builds, probes and pushes its own image and moves that tag to it.
  This includes a tag with no provenance attestation, one whose attestations all fail the terms, or an image with a different version or revision label.
  A rerun whose earlier attempt attested no image therefore builds again.
  A release build whose own version tag names an image that does not hold up builds too: the build pushes the commit's tag alone, so the version tag stays where it is until worker_image_release moves it, onto the new digest once its attestation verifies. An image whose labels worker_image_named rejects is therefore never the one a re-run of the release keeps.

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

The script compares both labels inside jq, as `release-push.sh version-tag` and worker_image_named compare them: a shell variable cannot hold a NUL byte and a substitution drops trailing newlines, so a label that differs from the release's only by one of those would read as equal in the shell, be kept here, and then be refused by version-tag on every re-run. It shows a label as JSON, so no line of its builder's text can start a line the runner reads as a workflow command.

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

The image target `//packages/daemon:worker_image` runs the same build as the build step (the
context, the Dockerfile, the platform, the four build arguments) with no output, and its data hold
every file the build copies, so the change that reached it is the one a release build builds.
worker-image.yaml runs no Bazel: its build step stays the image's published build, whose
provenance, metadata and cache settings guard what a release pins.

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

The step's limit caps its whole wait at worker-image.yaml's build job limit and 12 minutes for runners, which release-push.test.sh holds ([the build's limits](#why-every-build-step-has-a-timeout-below-the-jobs)).
That is a cap, not a promise that every build within its own limits is seen to finish: a dispatched run that queues behind another build of the same commit, a dispatch's or a release's, or waits long for a runner, can outlast it, and GitHub then stops the step at its limit, after the step's last log line named the run it was waiting for ([the grouping](#why-the-build-is-grouped-by-commit-and-never-cancelled)).
A reused run was dispatched before the step started, so waiting on it takes no longer than waiting on a run the step dispatches.
The dispatch that captured .github/scripts/testdata/dispatch-worker-image, run 47550988866, had completed when it was read 19 minutes after it was dispatched (17:59Z and 18:18Z on 2026-12-05).
The job's limit is what its steps can spend, by the sum that section gives.
The job runs on ubuntu-24.04-arm, as the select job does, since it builds nothing and waits on GitHub's API.

A dispatch's build that publishes is grouped by its commit with every other publishing build of that commit ([above](#why-the-build-is-grouped-by-commit-and-never-cancelled)), so a dispatch at a commit another dispatch or `release.yaml` is building waits for that build, and then keeps the image it pushed; a probe takes a group of its own.

That wait can outlast the step's limit, and the run that holds the group completes only after its `attest` job, so the script does not wait for that run to complete.
Once the run's jobs list a `build` job that has not started, the script reads the list of runs again: a run of `$SHA` there completed with success ends the wait, and else the script takes the holder, the oldest one there queued or in progress that it has not waited on, since a successful `build` job of `$SHA` built or kept its image.
The holder's build need not hold the group: a `build` job queued for a runner holds its commit's group, so when the script's own run is the oldest live run of `$SHA`, its own build holds the group while it waits for a runner, and the holder's waits behind it.
From the next round the script reads the holder's jobs instead of the list, and the success of the holder's `build` job ends the wait with success, whatever the holder's own status, naming the holder and the job.
That job's end without success, or jobs that list no `build` job, send the script back to the list.
While the run's jobs list no `build` job, none waits in the group yet, and the script reads the run alone, to tell whether it ended.
So each round reads the run's jobs and at most one more, the run, the list or the holder's jobs, except a round that reads the `build` job completed cancelled: that round reads the list again up to `MOVE_READS` times, `WAIT_SECONDS` apart, then the run it moves to once, if it moves to one.

