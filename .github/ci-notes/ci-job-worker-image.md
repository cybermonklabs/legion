# Notes for the worker-image job

The derivations and the history of the `.github/workflows/ci.yaml#worker-image` job, of
`.github/workflows/worker-image.yaml`, and of the `.github/workflows/e2e.yaml#head-worker-image`
job, which dispatches that workflow, each of which points into this file. Each `# why:` line of
those names the section below that holds the derivation or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Why the job runs on merge groups and the daily full run

The job calls worker-image.yaml, which builds packages/daemon/docker/worker.Dockerfile.
The Dockerfile's last step runs `legion probe-image` on the image it built, so a build that ends is a probed image.
Its `if:` is `(github.event_name != 'merge_group' || github.run_attempt == '1') && (github.event_name == 'merge_group' || github.event_name == 'schedule') && needs.changes.outputs.worker_image == 'true'`.
It runs on the first attempt of a selected merge group and on every selected daily full-run attempt on `main`.
It needs `changes` alone, and no job but `ci-ok` needs it, so the build runs beside the suites and adds nothing to a group's wait but its own time.
The `worker_image` output reports the configured population for `//packages/daemon:worker_image` and `//.github/ci/jobs:worker-image_steps`; merge groups and schedules request the full eligible population.
The daily run selects every eligible configured unit, so it also runs the steps "Set up Bazel" and "Build the image target with Bazel".
Both CI calls pass `publish: false`: they build and probe, push and attest nothing, and leave the image outputs empty.
The daily run can save the Actions layer cache because it runs on `refs/heads/main`; that saves build layers, not a published image.

The final probe runs the image's own `legion`, both Oh My Pi plugins and the Claude lane.
A change that breaks any of them fails its merge group instead of merging.
Before the final probe, a runtime-stage RUN invokes `packages/daemon/docker/legion-carry-check/check.sh` by bind mount.
It runs the image's `legion-carry` from PATH on a branch that edits a Markdown section and a text file before main splits the Markdown file and renames the text file.
It checks exit 0, the two merge parents, the edits at their new paths, the renamed source's absence, and every other path against main byte for byte, including the split source's skeleton.
The script and its fixture do not ship, and its scratch repository and caches are removed on every exit.
`.github/scripts/check-image-trigger-paths.sh` fails when the image target's data miss a file the build reads.

Why the merge group. The merge group tests the tree that lands: its commit is the one main gets
when the group merges. A pull request's head is not that tree, and a later push replaces it, so a
build on each push of a pull request was waste.

The event term in the job's `if:` keeps the build off pull requests and ordinary dispatches of ci.yaml.
The output is not narrowed by event: check-image-trigger-paths.sh refuses that for a job whose called workflow publishes an image.
worker-image.yaml still publishes for `release.yaml` and for a dispatch of worker-image.yaml itself, whose `publish` input defaults to true, when `nats_source_candidate` is empty.
The checker reads the event term (`.github/scripts/check-image-trigger-paths.sh#gate_outputs`) and holds the admitted triggers to the build's inputs.

The re-run term. `github.run_attempt == '1'` is the form rule 13 of check-workflow-files.sh gives a
merge-group job (`.github/scripts/ci_workflow_rules.py#check_rerun_guard`).
That attempt guard applies only to `merge_group`; a scheduled re-run still builds and probes while ci-ok requires the selected caller to succeed.
A re-run attempt of a merge-group run skips the job, as it skips every job but `ci-ok` and `pr-title`: a group is tested once.

ci-ok's class.
`.github/scripts/ci-ok-classes.jq` reads the job into `selected_by`, by its `worker_image` output, and into `merge_group_only`, because its `if:` holds `github.event_name == 'merge_group'`.
The verdict step hands the class to ci-ok.sh as MERGE_GROUP_ONLY.
`.github/scripts/ci-ok.jq#selection` selects that class on a merge group and a scheduled run when `worker_image` is true.
A skip, cancellation or failure then fails ci-ok, including on the daily run.
`ci-ok.test.sh` and `ci-ok-report.test.sh` hold the class.

A pull request and a dispatch of ci.yaml skip this job, whatever their change.
Main's published image comes from `release.yaml`'s call of worker-image.yaml, which builds and probes the image or keeps the image its commit's tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).

## Why the image target leaves out daemon test files and testdata

The image target `//packages/daemon:worker_image` holds packages/daemon, packages/envoy and packages/pi-legion by their `context_tree` aggregates, and packages/contracts and the tools packages `legion-carry` builds from by their `context_files` filegroups.
`bazel/tree-aggregates.sh` writes the aggregates, and the Go macros of `bazel/go/defs.bzl` declare each Go package's `context_files`.
A package's `context_files` is every file of it but its Go test files and its testdata (`CONTEXT_EXCLUDED`: `**/*_test.go`, `**/testdata/**`).
So a change to only daemon or tools Go test files, or only files under a directory named `testdata`, reaches no target of the job's unit, though a merge group's first attempt still runs the worker-image job, since a merge group requests the full eligible population.
The root `.dockerignore` drops the same kinds of file from the build's context.
Its lines `packages/daemon/**/*_test.go` and `tools/**/*_test.go` stand beside Envoy's `packages/envoy/**/*_test.go`, and its line `**/testdata/**` drops every testdata directory.
The image target's data then leave out what the context lacks of those two kinds.

The reads below found no image build from the root context that reads either kind of file.
The worker Dockerfile's go stage builds `./cmd/legion`, Envoy's `./cmd/cipher` and tools' `./moves/cmd/legion-carry`, its go-notices stage runs go-licenses over the same three, and no stage runs `go test` or `go vet`.
`go build` compiles no `_test.go` file into a binary.
On 2026-12-05 `go list -deps` read the closure of each Go binary an image of the root context then built, and listed no package that embeds a testdata path and no `packages/envoy/internal/testnats`, the test-helper package whose `packages/envoy/internal/testnats/grant.go` embeds two testdata files.
The closures were 1,462 packages for the worker image's `./cmd/legion`, 646 for `./cmd/cipher`, which the worker and Envoy images both build, 1,079 for the Envoy image's `./cmd/listener`, `./cmd/dispatch` and `./cmd/cipherd` together, and 207 for the merge-window image's `./cmd/merge-window`.
That read covers the embed patterns and the imports of those closures; it is no survey of every file of the repository.
`.github/scripts/check-image-build-inputs.sh`, which the lint job runs on every change, fails a Bun build of an image stage that imports a file the root `.dockerignore` drops, the worker image's plugin stage and the Envoy image's web stage among them; it does not read a file a build opens by path at run time.
The Envoy and merge-window builds share the root `.dockerignore`, so the `**/testdata/**` line narrows their context too.
The merge group runs `envoy-smoke` and `merge-window-image` whenever a change selects them, and so builds both on the tree that lands.

`.github/scripts/check-image-trigger-paths.sh` holds the image target's data to the context.
Its forward check refuses data that miss a file the context keeps: with the daemon test line gone from the `.dockerignore`, the data would leave out test files the build copies, and the check names one.
Its rule 6 refuses data that hold a file no build reads, for a merge-group trigger the changes job's Bazel answer selects as for a pull request, outside a directory a COPY reads.
It passes the worker-image job over, since the job runs its image target with Bazel beside its build and so does more than build an image; nothing but `CONTEXT_EXCLUDED` keeps a test file out of the data.
`.github/scripts/check-image-trigger-paths.test.sh` holds both refusals on a miniature of the router's merge-group call, and the data that leave out a test file and a testdata file pass there.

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
The registry, README and other tools commands are not image inputs.
The TypeScript bridge, its manifest and its lockfile remain inputs under `internal/tsbridge`.
The image target holds `//tools:go.mod`, `//tools:go.sum` and the `context_files` of `tools/moves/cmd/legion-carry` and of each of the eight `tools/moves/internal` packages the context keeps.
It holds no file of `internal/testrepo` or `internal/splittest`, so a change to only those two packages, or only to tools' Go test files or testdata, reaches no target of the job's unit.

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

## Why the workflow has build-only and attest-only calls

`release.yaml` calls this workflow twice in one run.
Its build-only call sets `skip_attest`, builds the image and pushes its `sha-` tag, or keeps the image that tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
Its attest-only call sets `attest_digest` to that digest and skips the build.
It attests after the caller's own publish job, only when the build-only call built and pushed the image.
The attest-only call also sets `skip_attest` when the plugin pair did not publish or the build-only call's `kept` output is `true`.
When the build-only call kept an image, both jobs in the attest-only call skip, so that call reports `skipped`.
`worker_image_release` admits a skipped call only together with the build-only call's `kept=true`, then verifies that digest before tagging or naming it.
A failed or cancelled attest-only call remains refused even with `kept=true`, as does a skipped call without it.

`ci.yaml`'s merge-group and daily calls leave both inputs unset and build and probe in one run.
The CI calls set `publish: false`, so the kept step skips and they push and attest nothing.
A `workflow_dispatch` run also leaves both inputs unset and keeps the default `publish: true`, unless the caller changes it.
A dispatch attests only an image it built and pushed; when it keeps an existing image it attests nothing.
The build job runs when `attest_digest` and `nats_source_candidate` are both empty, including `release.yaml`'s build-only call.
A source-proof dispatch sets `nats_source_candidate`, so the build job, and with it every push, kept read and digest record, skips ([its section](#why-source-proof-cannot-publish-or-attest)).
`.github/scripts/check-image-trigger-paths.sh` admits these two call-mode terms.

## Why the workflow declares these permissions

This workflow has no `pull_request` or `merge_group` trigger of its own.
No pull request calls it, and a merge group's run is `ci.yaml`'s call on `merge_group`, which gets this same token.
The legion version tag and the release note run in `release.yaml`'s own `worker_image_release` job.
The release note needs `contents: write`.
The build job signs in to its Bazel cache with `id-token: write` (.github/ci-notes/ci-caches.md#the-remote-cache), and the `attest` job's attestation needs it too; `attestations: write` belongs to `.github/workflows/worker-image.yaml#attest` alone, which both CI calls skip.

A merge group whose change drops that `if:` gets those scopes too.
Its attestation is still refused because its certificate names the queue's branch (`refs/heads/gh-readonly-queue/main/…`), never `refs/heads/main`.
`docs/kubernetes.md`, "Pin by digest, never by tag", gives the verification command.

`actions: read` and `checks: write` are the scopes of the build's ci-ok report, which receives `ci-ok-changes` on `ci.yaml`'s merge-group and daily calls.
`release.yaml`'s calls grant them too, since GitHub refuses a caller that grants less than this block declares.

The build job declares no block, so the workflow's block applies to it: `packages: write`, the `actions: read` and `checks: write` of its ci-ok report, and `attestations: read`, the scope of its kept step's read of the tagged image's attestations on a release build ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
The `attest` job declares its own block.
Every caller grants `attestations: write`, which covers that read.

## Why a merge group pushes and attests nothing

On ci.yaml's merge_group and daily calls, worker-image.yaml builds the run's commit and stops there.
The Dockerfile's last step has run `legion probe-image` on the image by then.
The build step's `push` and the Record digest step's `if:` both require `inputs.publish && github.event_name != 'merge_group'`.
The `attest` job requires the same terms alongside its existing build-result and `skip_attest` terms.
The CI caller sets `publish: false`, so the daily call pushes and attests nothing, just like the merge-group call.
The call's `ref`, `image` and `digest` outputs are empty on both, and ci.yaml reads none of them.
The group's commit is the one main
gets when the group merges: the queue lands a group by pushing its tested head onto main
(.github/workflows/main-bypass-check.yaml says so), and main takes a group's commits as the group
built them (scripts/daemon-contract-order.sh). A push from the group would publish a `sha-<12>`
tag of main's next commit that no run of main attested; a non-release run on that push would
then keep an image main never built and could not attest it as main's build.

Only ci.yaml runs on merge_group: rule 15 of check-workflow-files.sh refuses any other workflow that
does.
The merge-group event prevents publication even if a caller leaves `publish` true.
The daily CI call disables publication with `publish: false`, which also prevents it from keeping an existing image instead of building and probing.
Other callers keep the default true and push, or keep the image their commit's tag names, and attest only a digest they built and pushed: release.yaml's two calls, on a push to main or a dispatch of release.yaml, and a dispatch of worker-image.yaml itself, of main or of a branch.
The workflow's `permissions:` block keeps `packages: write` and `attestations: read` for those runs: GitHub holds every caller to the whole block, and both CI calls grant it too.

## Why the build is grouped by commit and never cancelled

Concurrency is job-level rather than workflow-level because this file is a called workflow.
Job-level concurrency behaves identically for its two triggers, `workflow_call` and `workflow_dispatch`.
`BUILT_SHA` is `github.sha`, the commit the build uses and the `sha-` tag names.
That is the merge group's commit for `ci.yaml`'s call and the triggering commit for `release.yaml`'s call and `workflow_dispatch`.

The build job's `concurrency` is `group: worker-image-${{ github.sha }}` with
`cancel-in-progress: false`: one group per built commit. A run of one commit shares no group with
another commit's, so a pending run of one commit never drops another's, and no run cancels a build
that has started. A build of the same commit that is still pending is cancelled, though, when the
next one is queued, and `.github/scripts/dispatch-worker-image.sh` then takes instead a
successful dispatched run of the commit, else the oldest one still queued or running.
While each pull request called the file, its builds shared one group per pull request
number, with cancel-in-progress on pull_request, so a newer head's build cancelled an older
head's; no pull request calls the file now.

Two runs of one commit do share a group. A merge group's commit is the one main gets when the
group merges, so its build and the build of release.yaml's run on that push to main share one, and
they never meet: ci-ok needs the merge-group build, so that build ends before ci-ok passes, the
group merges and the push to main starts release.yaml. A re-run attempt of the group starts no
build, since the job's `if:` holds `github.run_attempt == '1'`. A dispatch of worker-image.yaml at a
commit another run is building waits for that build, and then keeps the image that build pushed
without reading attestations or labels and without adding an attestation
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

A merge group and a call with `publish: false` skip the step, so their build runs whatever the registry holds.
That build decides whether the group merges or proves the daily run's commit, and pushes nothing ([its section](#why-a-merge-group-pushes-and-attests-nothing)).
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
A merge group's commit is stamped in the order main takes it.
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

This repository's current callers select the copy at the commit they build. ci.yaml's merge-group
call and release.yaml's two calls name `./.github/workflows/worker-image.yaml`, which GitHub reads
at the caller's commit, and a dispatch of worker-image.yaml runs the file at the ref whose head it
checks out. Each of those builds a commit from after the cutover, so none of them takes the branch.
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
The build tags that image and pushes it only when `publish` is true, the event is not `merge_group`, and the kept step found no image to keep.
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
That includes the whole event payload, a merge group's head commit message among it.
Run 37187574912 confirmed the metadata logging even with `provenance: false` and `DOCKER_BUILD_SUMMARY` unset.

`BUILDX_METADATA_PROVENANCE=disabled` drops that key from the metadata file entirely.
`DOCKER_BUILD_SUMMARY=false` also drops the separate build-summary artifact and page.

## Why only main writes the layer cache

The layer cache is the GitHub Actions cache under the image's own `worker-image` scope.
The Envoy listener's build (`release-envoy-listener.yaml`, the default scope) therefore never replaces its index.
Every build reads it, but only a build on main writes it.
`release.yaml` calls this workflow on main pushes, and ci.yaml calls it on main's daily full run.
Off main, `cache-to` is empty, which passes no `--cache-to`.

A merge group's or a branch's build reads the entries main wrote and writes none.
GitHub never lets a main run restore another branch's entries, so neither can put a layer into the attested release build.
This keeps trusted and untrusted builds from sharing cache writes (BuildKit advisory GHSA-f2v9-hprr-32q3).
Entries off main take room too.
On 2026-10-27 the Actions cache held 10.80 GB of pull-request-scope buildkit entries.

`mode=min` exports only the final image's layers, not every intermediate stage's.
On 2026-10-28 main alone held 10.44 GB, 5.97 GB of it buildkit blobs, mostly this build's `mode=max` export.
That exceeded the repository's limit, so main evicted its own entries.
The Envoy listener measured 136.8 MB a run with `mode=min` against 1.6 GB with `mode=max`.
`ignore-error=true` keeps a failed cache export from failing the build that pushed the image a release pins, since the cache only saves time.

## Why the job builds its image target with Bazel after the build

`.github/ci/configurations.json` declares `worker-image/worker-image`, whose targets are the image target `//packages/daemon:worker_image` and the job's step files `//.github/ci/jobs:worker-image_steps`.
The changes job sets the `worker_image` output from that configured population ([its section](#why-the-job-runs-on-merge-groups-and-the-daily-full-run)).
`.github/scripts/build-worker-image.py --file packages/daemon/docker/worker.Dockerfile` is the target's command, and `check-image-trigger-paths.sh` finds the target by that `--file`.
With `NATS_IMAGE_SOURCE_JSON` empty or unset, the helper runs the same Docker command the target always ran, with no output: the context, Dockerfile, platform and four build arguments match the build step.
Its data hold every file the build copies, so the change that reached it is the one the build step built.
The steps "Set up Bazel" and "Build the image target with Bazel" run only where the changes job's `bazel_units` output lists that unit, which `ci.yaml`'s merge-group and daily calls pass in `ci-ok-changes`; `release.yaml`'s calls and a dispatch run no Bazel in the build job.
They run after the build step, on the job's builder (`--test_env=HOME`, where setup-buildx-action left it), so the target reads that build's cache, and the unit hands it the build arguments the build step computed (`--test_env`).
The build step stays the image's build: its provenance, metadata and cache settings guard what a release pins.

## Why the build ends with a ci-ok report

Only `ci.yaml`'s merge-group and daily calls pass `ci-ok-changes`.
The report step therefore runs on those calls and no others.
Where this job's result decides a merge group, it posts the failing ci-ok at once rather than at the end of the run.
`.github/actions/ci-ok-report` describes how.
The router requires every called workflow's job to end with this step, and rule 16 of `check-workflow-files.sh` holds it there.
The build checked out the run's own commit, whose `.github` holds the action, so no second checkout is needed.

## Why the image has a GitHub attestation

The `attest` job stores a GitHub artifact attestation only of a digest the same run built and pushed.
A branch dispatch publishes its commit's `sha-` tag too, where no tag exists yet, and a branch can edit this workflow.
A tag alone therefore cannot say which run published an image.
The attestation's Sigstore certificate carries this workflow file's identity, ref and commit and the calling run's repository, ref and commit.
Those come from the run's OIDC token, which no workflow edit can change.
The `gh attestation verify` command in `docs/kubernetes.md`, "Pin by digest, never by tag", accepts only a digest this repository's main attested.

A branch's attestation names the branch, so that command refuses it.
Consumers name this workflow file in that command, so moving the attestation to another workflow breaks every one of them.
A merge group's run and the daily CI run push nothing and skip this job.
The [permissions section](#why-the-workflow-declares-these-permissions) covers a change that removes that `if:`.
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

Five hosted proofs run the worker image of their checkout's own commit, ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD>, which `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_worker_image` reads by digest.
They are shared-clone-kind.sh, shared-review-kind.sh, cache-remake-kind.sh, issue-pod-start-kind.sh, and issue-pod-start-small-kind.sh, which runs issue-pod-start-kind.sh with --small.
Their rows in .github/e2e-scripts.json carry `"head_worker_image": true`.
The last case of .github/scripts/select-e2e-proofs.test.sh holds that list to what scripts/e2e calls: it fails for a script that calls kind_sandbox_worker_image, or execs one that does, and is not on it.

No pull request builds that image now.
The router's job runs on merge groups and the daily full run ([its section](#why-the-job-runs-on-merge-groups-and-the-daily-full-run)), and neither call pushes an image ([its section](#why-a-merge-group-pushes-and-attests-nothing)).
A branch commit may have no published `sha-` tag.
The e2e run of a kind proof makes sure a build of its own commit runs, whether or not the tag exists: it waits on a dispatched build of that commit that is queued, in progress or has succeeded, and dispatches one when there is none.
When the select job writes head_worker_image=true, the `.github/workflows/e2e.yaml#head-worker-image` job runs `.github/scripts/dispatch-worker-image.sh`, which reads worker-image.yaml's dispatched runs of the run's commit (`github.sha`), dispatches worker-image.yaml on the run's branch (`github.ref_name`) when none of them can be reused, and waits for the `build` job of the run it took to publish the image.
That job builds the image, runs `legion probe-image` on it and pushes its tag, or keeps the image the tag already names, which the build that pushed it probed ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
The script does not wait for the run's `attest` job, which gives the proof nothing it reads: the proof reads the `sha-` tag by digest and verifies no attestation.
While the run's jobs list a `build` job that has not started, that job waits in its commit's build group or for a runner, and a run of `$SHA` listed whose `build` job published, or the publishing `build` job of the oldest other run of `$SHA` queued or in progress that the script has not waited on, ends the wait with success too, as the end of this section says.
The proof job's `if:` is `!cancelled() && needs.select.result == 'success' && (needs.head-worker-image.result == 'success' || needs.head-worker-image.result == 'skipped')`.
Every other proof skips that job and runs as it did, and a failure or a cancellation of that job holds the kind proof back, so it never starts on an image that no `build` job of its commit published.

A `build` job published the image only where it completed with success and so did its "Record digest" step.
That step runs only where `publish` is true outside a merge group, and fails unless the build step pushed a digest or the kept step read the one the commit's tag names, so a kept image counts and a run with `publish: false` does not.
A run with `nats_source_candidate` skips its `build` job and completes with success all the same.
The script reads the step from each job list it already reads, the `build` job's `steps`, and reads the jobs of each listed run that completed with success before it takes that run.
A run whose `build` job completed without publishing is passed over: the script takes it neither as a success, nor as a holder, nor as a run to wait on.
If the script had already begun waiting on a reused run when its `build` job skipped or succeeded without publishing, it passes that run over, reads the complete list once again and uses the same selection: an existing publishing run, an untried live run, or its one dispatch.
A run the script dispatched itself that records no digest still fails the wait: the script never dispatches a second replacement or treats missing publication as success.
Only cancelled builds count toward the three cancellation moves; passing over a manual proof does not consume one.

Only a row that is `dispatch_only` may carry the key, and the selector refuses it on any other row.
A label run checks out a pull request's merge commit and the nightly main's head, and neither is a branch to dispatch the build on.

Before it dispatches, the script reads worker-image.yaml's runs with `event=workflow_dispatch` and `head_sha=$SHA`, every page (`--paginate`, `per_page=100`), through `.github/scripts/gh-read.sh#gh_read`.
Before selecting a reusable run, `.github/scripts/workflow-run-pages.jq` checks that every page gives the same nonnegative integer `total_count`, that the distinct run IDs account for that count, and that no ID occurs twice.
It refuses a count of 1,000 or more, GitHub's cap for a filtered workflow-run list, even when every returned row has a different ID.
The worker-image script takes the newest listed run whose `build` job published, else waits on the oldest that is queued or in progress, and dispatches nothing.
A run of `$SHA` that ended any other way, a success that published nothing among them, is not reused, since the run whose `build` job the proof waits for must publish, and the script dispatches a new build once, as below.
It prints which case it took, the reused run's id and URL or the dispatched run's, so the e2e log names the build the proof waited on.
When GitHub refuses every read of that list, the script cannot tell whether a build of `$SHA` already runs, and exits 1 without dispatching.
An incomplete, capped or otherwise invalid list fails with its reason, without a retry or dispatch.
In particular, an omitted build of `$SHA` is not evidence that the build must be dispatched again on a branch whose head may have moved.

Only a run of `$SHA` itself can stand in for the build.
A build pushes the `sha-` tag of the commit it checked out, and the proof reads the tag of its own commit, so a run of any other commit, an older head of the branch or main's, builds an image the proof never reads.
The list query names `$SHA` as its `head_sha`, and the run's `head_sha` check below holds a reused run, and one the script moves to after a cancelled build, to `$SHA` as it holds a dispatched one.
A published run the list names after the script has taken its run, and the holder's `build` job publishing (the end of this section), are taken on the list query's `head_sha=$SHA` filter and that run's jobs, since no read of the run itself follows them.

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
Once the run's jobs list a `build` job that has not started, the script reads the list of runs again: a run of `$SHA` there whose `build` job published ends the wait, and else the script takes the holder, the oldest one there queued or in progress that it has not waited on or passed over, since a `build` job of `$SHA` that published built or kept its image.
The holder's build need not hold the group: a `build` job queued for a runner holds its commit's group, so when the script's own run is the oldest live run of `$SHA`, its own build holds the group while it waits for a runner, and the holder's waits behind it.
From the next round the script reads the holder's jobs instead of the list, and the holder's `build` job publishing ends the wait with success, whatever the holder's own status, naming the holder and the job.
That job's end without success, or jobs that list no `build` job, send the script back to the list, and its success without publishing, or its skip, passes the holder over too.
While the run's jobs list no `build` job, none waits in the group yet, and the script reads the run alone, to tell whether it ended.
So each round reads the run's jobs and at most one more, the run, the list or the holder's jobs, and the jobs of each run the list names completed with success that it has not passed over, except a round that reads the `build` job completed cancelled: that round reads the list again up to `MOVE_READS` times, `WAIT_SECONDS` apart, then the run it moves to once, if it moves to one.
Passing over a reused nonpublishing run makes one complete-list read, followed by the selected run's head read, with the existing first-dispatch read bounds where it starts a run.
Unknown or incomplete lists still fail without a dispatch.
The shared selection step reads the head before it accepts a completed publishing run or waits on a live or newly dispatched run.

## Why source proof cannot publish or attest

Both `workflow_call` and `workflow_dispatch` accept `nats_source_candidate`, an optional JSON string whose default is `""`.
No candidate identity is a production default.
With it empty, the `build` and `attest` jobs run as they always did, and the five source jobs below skip.
`publish` still defaults to `true`, so a source-proof dispatch sets `publish: false` explicitly.

A candidate skips the `build` job outright: its `if:` requires `nats_source_candidate == ''` beside `attest_digest == ''`.
No registry login, kept read, publishing build or digest record runs, and the call's `ref`, `image`, `digest` and `kept` outputs stay empty.
The `attest` job also requires the input empty, so a candidate passed to an attest-only call attests nothing either.

The `source-input` job runs only with a candidate, holds no permissions, and exits 64 unless `publish` is `false` and `attest_digest` and `image` are empty.
So a candidate beside `publish: true`, or beside an attest-only call's inputs, fails the run instead of skipping it quietly.
The other source jobs `needs:` it, so none of them starts after a refusal, and none runs when the input is empty.
The JSON itself is checked by the shared staging helper before any image build.

With a valid candidate, `source-worker-image` proves the worker image, and three jobs call existing reusable workflows: `ci-job-merge-window-image.yaml` with `job: intake-images`, the same file with `job: merge-window-image`, and `ci-job-envoy-smoke.yaml`.
Each call passes the candidate as its typed string input `nats-source-candidate`, an empty `ci-ok-changes`, and the cache secrets.
Each grants only `contents: read` and the `id-token: write` its Bazel cache sign-in needs, so no source job holds `packages: write` or `attestations: write`.
These are explicit image proofs: no new runner, workflow file, pull-request or merge-group selector, or dispatch of the whole of ci.yaml.
The three calls still leave their called files under rule 12 of `check-workflow-files.sh`: `ci_workflow_rules.py#dispatch_only_calls` reads a call that `needs:` only a job whose `if:` is exactly `inputs.<name> != ''`, on an input only a dispatch can set, as a call made on a dispatch alone, which adds no push to the file's runs.

The candidate reaches a step only through `env:` (`NATS_IMAGE_SOURCE_JSON`) and Bazel's quoted `--test_env="NATS_IMAGE_SOURCE_JSON=$NATS_IMAGE_SOURCE_JSON"`, and a reusable workflow only through its typed input.
No JSON is interpolated into shell source.

A source proof's run completes with success while its `build` job skips, and `.github/scripts/dispatch-worker-image.sh` takes no such run as a kind proof's image build ([its section](#why-a-kind-proof-dispatches-the-build-of-its-own-head-first)).

## Candidate source input

`nats_source_candidate` is a JSON object encoded as one string, not a configuration-file path.
It requires these fields from the reviewed candidate's source record:

- `importpath`: `github.com/nats-io/nats.go`, preserving the original import identity.

- `required_version`: the original module version being replaced.

- `replacement_path` and `replacement_version`: the exact versioned replacement module.

- `replacement_commit` and `candidate_tree`: full Git object IDs from the reviewed source.

- `sum` and `go_mod_sum`: the module zip and `go.mod` `h1:` checksums.

Staging verifies the downloaded zip and `go.mod` checksums, checks Go's origin commit when supplied, and records the supplied source identities.
It does not reconstruct a Git tree from the module zip.
Each final binary's observed dependency must match the original version and replacement path, version and zip checksum.

The shared CLI is `.github/scripts/nats-image-source.py stage --candidate-json JSON --source CHECKOUT --dest CONTEXT --out EVIDENCE` or `inspect --candidate-json JSON --image IMAGE --out EVIDENCE --binary /final/path`.
Repeat `--binary` for the complete product census; `--require-sdk` and `--no-sdk` annotate those same paths.
An extracted and parsed binary with the wrong source receives exit 65 and `source-selection-refusal`.
Invalid arguments receive exit 64; build, extraction, parsing and cleanup failures are not source-selection controls.

The `tooling-checks` unit also runs the helper regressions.
Its Go setup reads `go.work`, and the staging/BuildInfo tests use real fixture modules from an isolated file proxy without a Docker service or network download.
The separate worker cleanup regression checks a failed partial export's owned tag.

## Why source proof loads and inspects the candidate worker image

`source-worker-image` runs the existing `//packages/daemon:worker_image` target directly with `--config=ci`, the candidate and the four build arguments, and keeps its build events beside the test log and outputs in the `bazel-bep-worker-image-source-1` artifact.
It does not hand arbitrary arguments to `.github/actions/bazel-test`, which still runs only an immutable configured-group plan.
It reuses the `build` job's checkout, contract-order step and BuildKit setup through YAML aliases, so it builds the same commit with the same stamp on the same pinned builder.
It keeps the `build` job's 30 minutes and the target's test timeout at 1800 s; a measured run would justify any other bound.
The target's data include both helpers, the Docker context and `//:go_work`, which holds all three consuming manifest pairs, the root workspace files and the unchanged tools manifest pair.

`.github/scripts/build-worker-image.py` first calls `.github/scripts/nats-image-source.py stage` to copy a disposable context and apply the same verified versioned replacement in Envoy, daemon and infra.
Staging changes no manifest in the checkout, no Dockerfile and no tools pin.
The worker recipe keeps its root workspace: its go-modules stage drops only `./packages/envoy/infra`, retaining daemon, Envoy and tools.
The same download, notices and final compile stages read those staged manifests.
The existing revision, contract-order and plugin-version build arguments reach the candidate build unchanged.

The helper builds one image, the candidate, from the staged context with the existing worker Dockerfile, `linux/amd64`, `--provenance=false` and `--load`, never `--push`.
Its private local tag is unique to the helper's scratch directory.
The helper disables build metadata provenance in source mode and writes the build's command, log, image ID and metadata to the target's undeclared outputs.
It adds no candidate cache export or release record.
With the input empty the target's build has no output, and the workflow's production tags, stamp and plugin inputs, layer-cache settings, kept-image decisions and attestation rules are unchanged.

The final runtime `COPY` destinations, rather than the Go build-stage paths or a presumed `/usr/local/bin` path, define the product binary census:

| Final runtime file | Build source | Source assertion |
| --- | --- | --- |
| `/opt/legion/bin/legion` | `packages/daemon/cmd/legion` | NATS must be present and use the candidate replacement. |
| `/opt/legion/bin/agent-secrets` | `packages/envoy/cmd/cipher` | Record actual NATS presence or absence; any present dependency must use the candidate replacement. |
| `/opt/legion/bin/legion-carry` | `tools/moves/cmd/legion-carry` | NATS must be absent. |

The inspector call lists all three binaries.
The shared inspector reads the actual loaded image, creates a container without starting it, extracts the final runtime files and retains their SHA-256 values and raw/parsed `go version -m -json` BuildInfo.
It checks any observed original NATS dependency against the candidate replacement path, version and h1 sum.
Third-party tools that do not build from this checkout are not product binaries in this census.
No image binary is executed by the inspector; the Dockerfile's existing runtime probes still gate the build.

This job proves the candidate worker image's selection and nothing more: it builds no unreplaced worker image and runs no worker-specific negative.
The image-level negative of the source proof is the intake receiver's and processor's upstream control (`nonworker-image-source.sh#nats_source_upstream_control`): an actual unreplaced image's actual binary must reach the inspector's exit-65 `source-selection-refusal`, beside the shared inspector's own regression tests.

The `bazel-bep-worker-image-source-1` artifact retains `bep.json`, the execution log, the target's `test.xml` and `test.log`, and its undeclared outputs.
Those outputs contain `build-inputs.json`, `proof.json`, `stage.log`, `stage/`, and `candidate/`: `build-command.json`, `build.log`, `image.id`, `build-metadata.json`, `inspector.log`, `inspector.exit` and `inspect/`.
The inspector's `inspect/binaries/000/`, `001/` and `002/` directories retain the extracted binaries and their raw/parsed BuildInfo beside `inspect/report.json`.
Source, candidate, manifest-before/after and actual-staged-change receipts come from staging; final binary hashes and the actual image identity come from inspection.
The artifact collection runs after failure too, before the runner is discarded.
The helper registers its unique local tag before starting the build, so cleanup attempts that tag even when an export loads it and then fails before writing an image ID or metadata.
Build/setup failures remain exit 1, including a Docker build that returns 65; only a shared-inspector source refusal can supply source exit 65.
It removes no caller-owned tag, and its scratch context stays under `TMPDIR` or `TEST_TMPDIR`.

