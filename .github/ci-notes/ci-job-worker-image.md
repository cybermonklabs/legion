# Notes for the worker image's build

The derivations and the history of `.github/workflows/worker-image.yaml`, which tests, builds and
publishes the worker image `//packages/daemon/image:image`, and of the
`.github/workflows/e2e.yaml#head-worker-image` job, which dispatches that workflow, each of which
points into this file. Each `# why:` line of those names the section below that holds the
derivation or the record its job or step rests on.
A value's own arithmetic stays beside the value.

## Where CI builds the worker image

The image is `//packages/daemon/image:image`, an `oci_image` that `packages/daemon/image/BUILD.bazel` composes from its layers on standard rules.
CI builds it as it builds any target: the image's four container tests, `:probes_test`, `:release_marker_refusal_test`, `:tar_control_test` and `:postinst_parity_test`, are `requires-docker` tests tagged `x86_64` and `merge-group-placement`, so a `test-x86_64` leg runs them on every route but a pull request, and the remote cache serves each result whose inputs did not change.
Each starts its containers in the leg's own test Docker, which cannot pull, so no leg pushes or attests an image ([its section](#why-the-ci-build-pushes-and-attests-nothing)).
ci.yaml calls no worker-image.yaml: that workflow is the publishing build, which `release.yaml` calls on a push to main and a dispatch of worker-image.yaml runs on any branch.
Main's published image comes from `release.yaml`'s call of worker-image.yaml, which tests, builds and pushes the image or keeps the image its commit's tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).

## Why the worker image reads the tools module

`legion-carry` is a separate executable of the tools module, not a package the daemon links.
The root `go.work` uses `./tools` beside the daemon and Envoy modules, and the image builds it with rules_go in that one workspace, as it builds `legion` and `agent-secrets` (`packages/daemon/image/go/BUILD.bazel`).
`.github/scripts/check-go-work-sum.sh` holds the root `go.work.sum` and each used module's `go.sum` to what a download in the root workspace needs, and each module's `go.mod` to the workspace's resolution.
The release caller's push paths name tools' module files and the carry's packages, `tools/moves/cmd` and `tools/moves/internal`, less tools' test files, its testdata and the two helper packages only tests import (`internal/testrepo`, `internal/splittest`).
`LEGION_VERSION_ARGS` names the same, so a tools-only fix releases a legion version whose pin can deliver the image.
Its `:(exclude)` pathspecs exclude tools' test files, testdata and both helper packages.
`release-push.sh` passes those pathspecs to `release-bump.sh`, which gives them to `git rev-list` and `git log` unchanged.
`.github/scripts/check-legion-release-paths.sh` reads the daemon binary's dependency closure and the module files of the root workspace, so it does not check the carry's source paths.

On 2026-12-09, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C tools list -deps ./moves/cmd/legion-carry`, which reads the root `go.work`, listed 178 packages.
Its first-party closure contained the command and `internal/{carry,check,gitx,manifest,refuse,transform,tsbridge,vcs}`.
Neither `internal/testrepo` nor `internal/splittest` appeared.
The only package with embed patterns or embedded files was `internal/tsbridge`, which embeds `bridge.ts`, its `package.json` and its `bun.lock`.
No package in that closure embedded a `testdata` path.
This reading covers the carry's production imports and embeds, not every file in the tools module.

## Why the workflow has build-only and attest-only calls

`release.yaml` calls this workflow twice in one run.
Its build-only call sets `skip_attest`, tests and builds the image and pushes it and its `sha-` tag, or keeps the image that tag already names ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
Its attest-only call sets `attest_digest` to that digest and skips the build and the push.
It attests after the caller's own publish job, only when the build-only call built and pushed the image.
The attest-only call also sets `skip_attest` when the plugin pair did not publish or the build-only call's `kept` output is `true`.
When the build-only call kept an image, the build, push and attest jobs of the attest-only call skip, so that call reports `skipped`.
`worker_image_release` admits a skipped call only together with the build-only call's `kept=true`, then verifies that digest before tagging or naming it.
A failed or cancelled attest-only call remains refused even with `kept=true`, as does a skipped call without it.
The targets job runs in both calls, so the attest job of the attest-only call reads the image's name from it, as every other job does ([its section](#what-the-targets-job-derives-and-why-it-holds-no-credential)).

release.yaml's calls are the only callers; no workflow of CI calls it.
A `workflow_dispatch` run also leaves both inputs unset and keeps the default `publish: true`, unless the caller changes it.
A dispatch attests only an image it built and pushed; when it keeps an existing image it attests nothing.
The build job runs when `attest_digest` is empty, including `release.yaml`'s build-only call.

## Why every job declares its own permissions

This workflow has no `pull_request` or `merge_group` trigger of its own, and no workflow a pull request or a merge group runs calls it.
The legion version tag and the release note run in `release.yaml`'s own `worker_image_release` job.

The workflow's block is empty, and each job declares its own, as `release-envoy-listener.yaml`'s jobs do: the job that runs dependency code holds no write scope, and the jobs that hold a credential run none.
`.github/scripts/check-release-credentials.sh` holds that split, since this workflow is in its `WORKFLOWS`.

- The targets job reads `contents` for its checkout, and nothing more.
- The build job runs Bazel, the repository's rules and every tool they fetch, so it holds read scopes alone: `contents` for its checkout, `attestations` for its kept step's read of the tagged image's attestations on a release build, and `packages` for its kept step's read of the commit's tag where the package is private, as a scratch package is ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
  The public `legion-worker` package needs no scope for that read.
- The push job holds `packages: write` for the push and `actions: read`, and runs only the runner's own skopeo and docker buildx and the pinned download and login actions ([its section](#why-a-job-of-its-own-pushes-the-image)).
- The `attest` job holds `id-token: write`, the OIDC token Sigstore issues the signing certificate for, and `attestations: write`, to store the attestation (`.github/workflows/worker-image.yaml#attest`).

GitHub holds every caller to every scope those blocks declare, whatever the jobs' `if:`, so `release.yaml`'s calls grant them all.
A dispatch on a branch gets these scopes too; its attestation is still refused, because its certificate names the branch, never `refs/heads/main`.
`docs/kubernetes.md`, "Pin by digest, never by tag", gives the verification command.

## Why the CI build pushes and attests nothing

A test leg loads the image into its own test Docker and starts it there: its container tests probe the image, and nothing in the leg pushes it.
A merge group's commit is the one main gets when the group merges: the queue lands a group by pushing its tested head onto main (.github/workflows/main-bypass-check.yaml says so), and main takes a group's commits as the group built them (scripts/daemon-contract-order.sh).
A push from the group would publish a `sha-<12>` tag of main's next commit that no run of main attested; a non-release run on that push would then keep an image main never built and could not attest it as main's build.

worker-image.yaml's push job and the build job's digest record and uploads require `inputs.publish`, and the `attest` job requires the same term alongside its result and `skip_attest` terms.
Its callers keep the default true and push, or keep the image their commit's tag names, and attest only a digest they built and pushed: release.yaml's two calls, on a push to main or a dispatch of release.yaml, and a dispatch of worker-image.yaml itself, of main or of a branch.
A dispatch with `publish: false` runs the release's two tests and builds, archives, pushes and attests nothing.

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
building waits for that build, and then keeps the image that run pushed, where its push job has
pushed the commit's tag by then, without reading attestations or labels and without adding an
attestation ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
GitHub keeps one running and one pending run a
group, and a newer run replaces the pending one whatever cancel-in-progress says: a manual
`gh workflow run worker-image.yaml` at main's commit can replace release.yaml's pending build.
release.yaml's worker_image then fails, so worker_image_attest and worker_image_release skip and
nothing names an unattested image: that fails closed. Of a release run's two calls only the
build-only one's build enters the group: the attest-only call's build skips on its `if:`, and a
job its `if:` skips enters no job-level group.
The group holds the build job alone, not the push job after it: a push job in the group would wait
there behind the next run's build, as a pending job, and a third run of the commit would cancel it.

## Why the build keeps the image its commit's tag already names

The step "Keep the image the commit's tag already names" (id `kept`) runs `.github/scripts/worker-image-keep-tag.sh` before the job's first Bazel step.
It runs after the registry login because the tag read uses that credential.
The script reads `sha-<12 hex of BUILT_SHA>`, the tag this run would push, from the `meta` step's `tags` output, with the runner's `docker buildx imagetools inspect`.
Every later read names the digest that tag gave, so a push to the tag meanwhile changes nothing the step decides.
Where it keeps that image, it writes the image's digest as the step's `digest` output and `kept=true`.
Each step after it but the tripwire then skips on its `if:`: no history is fetched, no Bazel runs and nothing is archived or uploaded.
The build job hands that digest on as its `digest` output, and the image's name from the targets job with it as its `ref`, both written before any Bazel step could run; the push job skips, and the workflow's `digest` and `ref` outputs take the build job's.
The build job and the reusable workflow also expose `kept`, so both this workflow's `attest` job and release.yaml's attest-only call attest nothing the run kept.

A tag moves when a second build of its commit pushes, and that build pushes another digest, since the build is not reproducible.
A release names its image by digest, so after such a move the commit's tag names an image other than the one the release names.
The tag cannot say which run pushed the image under it: every push job of this workflow holds `packages: write`, a branch's dispatch among them, and a branch can edit the workflow to push any digest under the tag.
Only the image's attestation says that a run on main built it ([its section](#why-the-image-has-a-github-attestation)).
A run attests only a digest it built and pushed; a kept digest gets no new attestation from the keeping run.
That boundary lets non-release runs keep a tag during the interval between a build's push and its attestation without claiming another run's build as their own.

Only a release's own build may move an existing `sha-<commit>` tag:

- The registry holds no such tag: the run tests, builds and pushes, as before.

- A non-release run finds the tag: it reads only the digest, keeps that image and attests nothing.
  It reads no attestations, runs no `gh attestation verify` and reads no labels.
  This covers a dispatch from a branch or main, a push run with no release version, and the dispatch that `.github/workflows/e2e.yaml#head-worker-image` makes.

- A release build finds the tag: it keeps the image only when main's attestation for this commit verifies and the image's `org.opencontainers.image.version` label equals the release's version.
  The `meta` step's non-empty `release_version` output marks a release build: on main with `legion_version` set, it is the version the same step writes as the version label.
  The script receives it as `RELEASE_VERSION`; every other run receives an empty value.
  The verify uses the consumers' terms from `docs/kubernetes.md`, "Pin by digest, never by tag", also used by `.github/workflows/release.yaml#worker_image_release`: `--repo` this repository, `--cert-identity` this workflow at `refs/heads/main`, `--source-ref refs/heads/main`, `--source-digest` `BUILT_SHA` and `--deny-self-hosted-runners`.
  Only an attempt of that release writes its version as the label on main, so a release keeps only an image that an earlier attempt of it built and attested.

- Otherwise the release tests, builds and pushes its own image and moves the tag to it.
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

A call with `publish: false` skips the step, so its tests run whatever the registry holds, and it pushes nothing ([its section](#why-the-ci-build-pushes-and-attests-nothing)).
The build job's concurrency group is the commit ([its section](#why-the-build-is-grouped-by-commit-and-never-cancelled)), and it ends with the build job, before the push job pushes the archive and the tag.
So a second run of the commit can read the tag after the first run's build has ended and before its push job has written the tag, find none and build; the push job's tag rule then decides which image the tag names ([its section](#why-a-job-of-its-own-pushes-the-image)).
A release pushes its image before the attest-only call after `publish`.
A non-release run can therefore find that image before its attestation exists.
It keeps the image and attests nothing, so it cannot replace the image the release will name.

A dispatch on main also keeps an existing tag without attesting it, so the image has main's attestation only where a run on main built it.
If another run pushed a non-release commit's tag first, a later main run keeps that image without adding main's attestation.
Agent-infra's legion-pins check refuses a hand pin of that image.
Pin a release's image, or the image of a later main commit whose tag main's own run pushed first.

`.github/scripts/worker-image-keep-tag.test.sh` runs the script against a stand-in `docker` and a stand-in `gh` for each case above.

## Why the build job fetches history before Bazel

The worker's release status, `packages/daemon/image/status/status-release.sh`, stamps the built commit's contract entries in main's merge order, which the image's `legion` links (`scripts/daemon-contract-order.sh --stamp HEAD`).
The checkout is one commit deep, and the order needs the built commit's history back to main's first-parent line and main's own history.
So the step "Fetch the history the contract order reads" fetches both, without blobs, because the script reads commits and trees alone, before the job's first Bazel step.
The status command refuses an empty stamp, and Bazel then fails the build, so no image of an unstamped `legion` is built.

On main, the stamp is the order every later build of main extends.
A commit a merge group built is stamped in the order main takes it.
A branch's commit is stamped as the branch holds it, and no production project runs such an image.

## What the targets job derives, and why it holds no credential

`.github/scripts/repo-paths.sh` derives the image repository from `$GITHUB_REPOSITORY` rather than a name written in this workflow.
Moving the repository to another owner or name therefore moves the image with it.

The push and attest jobs hold a credential, so they run no script of the checkout: `check-release-credentials.sh` counts a `scripts/` path as dependency code and refuses it in such a job.
The build job runs dependency code, so no value it writes after its first Bazel step may name what a release pushes, attests or names in its notes.
So a job of its own derives the name, with `contents: read` alone and a checkout that persists no credential, and ends in the `release-push.sh no-credential` tripwire, as `release-envoy-listener.yaml`'s targets job derives the listener's image for that workflow's credentialed jobs.
The build job reads the name from it for its tag and its kept step, and the push and attest jobs read it from the targets job too, each of which `needs` it, since `needs` is not transitive.
It runs in every call, the attest-only call among them, so the attest job reads the same name in both calls of a release.

## Why the release build reads no remote cache

The build job sets up Bazel with `./.github/actions/setup-bazel` and none of its four R2 inputs (`cache-r2-endpoint`, `cache-r2-bucket`, `cache-r2-access-key-id`, `cache-r2-secret-access-key`), on every ref.
A job with an empty cache input starts no remote cache ([ci-caches.md](ci-caches.md#the-remote-cache)), so the release reads no result that a run outside `main` could have written, and writes none.
`check-release-credentials.sh` refuses the build job any `secrets` reference but `GITHUB_TOKEN`, so no remote-cache credential can reach it, a branch dispatch included.
It restores the repository cache that `ci-caches.yaml`'s fill saves, whose every blob is held to its sha256; on `refs/heads/main` GitHub gives a run only the Actions-cache entries of `main`.
A cold release build measured inside the job's 30 minutes before this route was chosen: in a builds Job of 4 CPUs and a 14 GiB limit, with no disk, remote or repository cache, the stamped build of `//packages/daemon/image:image` took 787 s (Job `20261219T172342Z-9ff0536d4a18-7299`), against the 23 minutes the job's 30 leave with a 30% margin for run-to-run spread on hosted runners.
The release proof's dispatches measure it on the `ubuntu-24.04` class itself.

## What the release step tests, builds and hands on

The step "Test and build the release image" (id `release`) runs, with the release's status command, `bazel test` of `//packages/daemon/image:probes_test` and `//packages/daemon/image:tar_control_test`, and then, where the call publishes, `bazel build` of `//packages/daemon/image:image`.
Of the image's container tests, these two start the image the release ships, or its base: `:release_marker_refusal_test` fails on a release-stamped image by design, and `:postinst_parity_test` checks the captured tree against the base and the declared packages, not the shipped image.
Both are `requires-docker` tests, so setup-bazel starts the test Docker (`test-docker: "true"`).
`--test_env=LEGION_RELEASE_BUILD=true` reaches the probes' `release-revision-check.sh` through the probe runner's passthrough, so the probes refuse a release image that carries the CI build's fixed revision.

Every command takes `--stamp` and `--workspace_status_command=packages/daemon/image/status/status-release.sh`, which writes the release's commit, its contract order, the plugin versions the release resolved and the version label the `meta` step computed; the image's `legion` and its labels read them.
They also take `--jobs=4`, `--local_resources=cpu=4` and `--local_resources=memory=8192`, and the startup option `--host_jvm_args=-Xmx3g`.
The numbers are absolute because Bazel sizes its own bounds from the machine it reads: a builds Job's Bazel reads the node's 44 CPUs and its RAM, not the Job's limits, so with Bazel's defaults the Job that measured the build and the runner would build differently.
4 CPUs is the runner's count, and 8,192 MB is half its 16 GB.
In Job `20261219T172342Z-9ff0536d4a18-7299` the build's processes peaked at 2.97 GiB, the Bazel server's heap at 1,260 MB of its 3 GB, and the rest of the container's memory was page cache the kernel reclaimed, with no OOM kill under its 14 GiB limit.
Every command also takes `--lockfile_mode=error`, so a `MODULE.bazel.lock` the build would rewrite fails the release as it fails CI (`bazel/rc/ci.bazelrc`); the release takes that flag alone and not `--config=ci`, whose other settings serve CI's test legs.
`.github/scripts/worker-image-release-values.test.sh` runs the step out of the workflow with a stand-in `bazel` and holds its commands to these values.

The step then writes the image as an OCI archive from the `oci_image`'s own layout, not from its loader: `tar --create --dereference` of the layout's `oci-layout`, `index.json` and `blobs`, since on Bazel 8.9 the layout's blobs are relative symlinks (rules_oci 2.3.5 `oci/private/image.bzl:150`, `oci/private/image.sh:36-44`), as `release-envoy-listener.yaml`'s legs write theirs.
"Record the archive's digest" reads the archive's single manifest digest from its `index.json`, the digest the `oci_image`'s own `.digest` target writes, and refuses an index of another shape.
The archive and a file named for its digest are uploaded as the artifacts `worker-image-oci` and `worker-image-digest` for the push job, and the job ends in the tripwire.

## Why a job of its own pushes the image

The build job runs dependency code and holds no write scope, so a job that runs none pushes what it built, as `release-envoy-listener.yaml`'s `docker_push` pushes the listener's archive.
The push job downloads the two artifacts, logs in, and pushes the archive with the runner's skopeo, `skopeo copy --all --preserve-digests oci-archive:<archive> docker://<image>@sha256:<digest>`, which refuses a digest the archive's manifest does not have.
It reads the registry's copy back and hashes it, and fails unless it is the digest the build job recorded.
It takes the image's name from the targets job, so the job that ran dependency code chooses neither the repository nor the tag the credentialed push writes.
The digest it read back and `<image>@<digest>` are its `digest` and `ref` outputs, which the workflow's `digest` and `ref` outputs take, which the attest job attests and which release.yaml's `worker_image_release` names on the release.
`retried` makes each push and read up to three times, 1 s and then 2 s apart.

Then it writes the commit's tag, `sha-<12 hex of BUILT_SHA>`, by the rule of the comment at the step.
A release, the run whose `meta` step gave a `release_version`, copies the tag from the pushed digest with `skopeo copy --all --preserve-digests` and reads the tag's manifest back and hashes it, as the build step it replaced moved the tag, and reads nothing first, so no read can fail it.
Any other run first reads the tag's digest with the runner's `docker buildx imagetools inspect`, as the kept step reads it: where the registry holds no tag it writes the tag the same way, where the tag already names the digest it pushed it leaves it, and where the tag names another digest it keeps the tag and prints a warning naming both digests, and does not fail.
The window this rule answers: the build job's concurrency group ends with the build job, before the push job writes the tag ([its section](#why-the-build-is-grouped-by-commit-and-never-cancelled)), so a second run of the commit can read no tag in its kept step and build while the first run's push is still to come, and its push then meets a tag the first run wrote.
Without the rule the later push would move the tag, and a dispatch could move the tag off a release's image.
A failure there would fail a release that follows a dispatch of its commit, since a release's version label gives its image another digest than the dispatch's, so a run that is no release keeps the tag and warns instead.
`.github/scripts/worker-image-release-values.test.sh` runs the step out of the workflow with a stand-in skopeo and docker for each case of the rule.

Its condition, `always() && inputs.publish && needs.build.result == 'success' && needs.targets.result == 'success' && needs.build.outputs.kept != 'true'`, calls `always()` because the build job upstream carries an `if:` of its own, and GitHub's implicit `success()` would otherwise decide it (`check-release-credentials.sh` rule 5).
The guard asks for `needs.build.result` because the condition reads the build job's outputs; the `needs.targets.result` conjunct, which the guard does not ask for, stays because a failed targets job would leave `$IMAGE` empty.
`timeout-minutes: 10`, as the listener's `docker_push`; e2e.yaml's wait for a run of this workflow adds it to the build job's 30, and 2 for runners, for its 42 ([its section](#why-a-kind-proof-dispatches-the-build-of-its-own-head-first)).
The job restores no cache (`cache-mode: none`), since it holds a credential, and writes the step summary that names the pushed image by digest, which `runtime.kubernetes.image` pins.

## Why the builder skips its teardown

worker-image.yaml's build, while it ran `docker/setup-buildx-action`, set `cleanup: false`, as `.github/scripts/check-action-pins.sh` requires of every buildx step ([the rule's note](ci-job-lint.md#why-every-buildx-step-skips-the-builders-teardown)).
With the default, `cleanup: true`, the action's Post step removes the builder it made (`docker buildx rm`) on a runner GitHub discards when the job ends.
This build measured that teardown.
[Job 145770431233 of run 47550988866](https://github.com/cybermonklabs/legion/actions/runs/47550988866/job/145770431233), a dispatched build on `ubuntu-24.04` with the default, spent 57 s in it: its Post step's `docker buildx rm` ran from 18:10:20.68Z to 18:11:18.05Z.
With `cleanup: false` the builder goes with the runner.
The build now runs Bazel and sets up no buildx builder.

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
The [permissions section](#why-every-job-declares-its-own-permissions) covers a branch's dispatch.

The job attests the digest this run's push job pushed and read back or, in an attest-only call, the digest `attest_digest` names, which the caller must have built and pushed earlier in the same run.
A build-only call (`skip_attest`) and a call that kept an image skip it.
Any repository can call this public reusable workflow with any `attest_digest`.
Such an attestation names the caller's repository as its source and is stored there.
The verification command refuses it through `--repo cybermonklabs/legion`, `--cert-identity …/worker-image.yaml@refs/heads/main` and `--source-ref refs/heads/main`.
`release.yaml`'s own attest-only call attests only the digest its build-only call built and pushed in the same run; it sets `skip_attest` when that call's `kept` output is `true`.

Its condition calls `always()`, since the build and push jobs upstream carry an `if:` of their own (`check-release-credentials.sh` rule 5): `always() && inputs.publish && !inputs.skip_attest && needs.targets.result == 'success' && ((needs.build.result == 'success' && needs.build.outputs.kept != 'true' && needs.push.result == 'success') || (needs.build.result == 'skipped' && inputs.attest_digest != ''))`, which attests no image the push job did not push, and lets the attest-only call run past the build job it skips.
Its `needs.targets.result` conjunct stays for the push job's reason, though the condition reads no output of the targets job.
The subject's repository is the targets job's `image` output, derived with `.github/scripts/repo-paths.sh`, in both calls ([its section](#what-the-targets-job-derives-and-why-it-holds-no-credential)).
The job holds `id-token` and `attestations: write`, so it runs no script of its own to derive the repository, and it restores no cache (`cache-mode: none`).

## Why a kind proof dispatches the build of its own head first

Hosted proofs that read their checkout's own worker image use ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD>, which `scripts/e2e/lib/kind-sandbox.sh#kind_sandbox_worker_image` reads by digest.
Their rows in .github/e2e-scripts.json carry `"head_worker_image": true`.
The script scan in .github/scripts/select-e2e-proofs.test.sh finds those calls and wrapper scripts, requires the flag on their hosted rows, and checks the real selector's output for every hosted row.

No pull request publishes that image now.
ci.yaml's test legs push nothing ([its section](#why-the-ci-build-pushes-and-attests-nothing)).
A branch commit may have no published `sha-` tag.
The e2e run of a kind proof makes sure a build of its own commit runs, whether or not the tag exists: it waits on a dispatched build of that commit that is queued, in progress or has succeeded, and dispatches one when there is none.
When the select job writes head_worker_image=true, the `.github/workflows/e2e.yaml#head-worker-image` job runs `.github/scripts/dispatch-worker-image.sh`, which reads worker-image.yaml's dispatched runs of the run's commit (`github.sha`), dispatches worker-image.yaml on the run's branch (`github.ref_name`) when none of them can be reused, and waits for the run it took.
Its `build` job tests and builds the image and hands it over as an archive, and its `push` job pushes the image and the commit's tag, or the `build` job keeps the image the tag already names, which the run that pushed it probed, and the `push` job skips ([its section](#why-the-build-keeps-the-image-its-commits-tag-already-names)).
The tag exists only once the push job has pushed it, and the proof reads the tag by digest, so the wait ends when the run's `push` job succeeds, or when its `build` job has succeeded and its `push` job skipped; a `push` job that ends any other way fails the wait, naming it.
GitHub lists a job only once the jobs it needs have completed, so the `push` job can be missing from the run's jobs for a moment after the `build` job's success: that round reads the run as well, and a run that completed while its jobs list no `push` job fails the wait, with no result of that job.
The script does not wait for the run's `attest` job, which gives the proof nothing it reads: the proof reads the `sha-` tag by digest and verifies no attestation.
While the run's jobs list a `build` job that has not started, that job waits in its commit's build group or for a runner, and a run of `$SHA` listed completed with success, or the success of the `push` job of the oldest other run of `$SHA` queued or in progress that the script has not waited on, or its `build` job's success with its `push` job skipped, ends the wait with success too, as the end of this section says.
The proof job's `if:` is `!cancelled() && needs.select.result == 'success' && (needs.head-worker-image.result == 'success' || needs.head-worker-image.result == 'skipped')`.
Every other proof skips that job and runs as it did, and a failure or a cancellation of that job holds the kind proof back, so it never starts on an image that no successful `push` job of its commit pushed and no `build` job of its commit kept.

Only a row that is `dispatch_only` may carry the key, and the selector refuses it on any other row.
The nightly runs main's head, passes over every `dispatch_only` row and builds no worker image; main's head may have no image yet, because release.yaml's automatic builds depend on the push's paths.

Before it dispatches, the script reads worker-image.yaml's runs with `event=workflow_dispatch` and `head_sha=$SHA`, every page (`--paginate`, `per_page=100`), through `.github/scripts/gh-read.sh#gh_read`.
Before selecting a reusable run, `.github/scripts/workflow-run-pages.jq` checks that every page gives the same nonnegative integer `total_count`, that the distinct run IDs account for that count, and that no ID occurs twice.
It refuses a count of 1,000 or more, GitHub's cap for a filtered workflow-run list, even when every returned row has a different ID.
The worker-image script waits on one of the listed runs that completed with success, else on the oldest that is queued or in progress, and dispatches nothing.
A run of `$SHA` that ended any other way is not reused, since the run whose `push` job the proof waits for must also end in success, and the script dispatches a new build once, as below.
It prints which case it took, the reused run's id and URL or the dispatched run's, so the e2e log names the build the proof waited on.
When GitHub refuses every read of that list, the script cannot tell whether a build of `$SHA` already runs, and exits 1 without dispatching.
An incomplete, capped or otherwise invalid list fails with its reason, without a retry or dispatch.
In particular, an omitted build of `$SHA` is not evidence that the build must be dispatched again on a branch whose head may have moved.

Only a run of `$SHA` itself can stand in for the build.
A run pushes the `sha-` tag of the commit it checked out, and the proof reads the tag of its own commit, so a run of any other commit, an older head of the branch or main's, pushes an image the proof never reads.
The list query names `$SHA` as its `head_sha`, and the run's `head_sha` check below holds a reused run, and one the script moves to after a cancelled build, to `$SHA` as it holds a dispatched one.
A success the list names after the script has taken its run, and the holder's push (the end of this section), are taken on the list query's `head_sha=$SHA` filter alone, since no read of that run follows them.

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

The step's limit is 42 minutes, the sum of the limits of the two jobs it waits for and of their runners: worker-image.yaml's build job allows 30 and its push job 10, and 2 more cover the runners, 30 + 10 + 2.
It was first set to that sum while the script waited for the whole run, when the attest job's 10 stood where the push job's stands now, and the comments of the step and of the two jobs state it.
The build job's 30 moves only by the steps the release measurement decides (a larger runner class first, then a limit raised with its measured cold time), and the step's 42 then moves with it.
A reused run was dispatched before the step started, so waiting on it takes no longer than waiting on a run the step dispatches.
The dispatch that captured .github/scripts/testdata/dispatch-worker-image, run 47550988866, had completed when it was read 19 minutes after it was dispatched (17:59Z and 18:18Z on 2026-12-05).
The job's 45 minutes add the checkout's 3.
The job runs on ubuntu-24.04-arm, as the select job does, since it builds nothing and waits on GitHub's API.

The build job's concurrency group is the built commit ([above](#why-the-build-is-grouped-by-commit-and-never-cancelled)), so a dispatch at a commit another run is building waits for that build.
A kind proof dispatched on main is such a dispatch beside `release.yaml`'s build of main's head, and that section says how the two end.

That wait can outlast the step's limit, and the run that holds the group completes only after its `attest` job, so the script does not wait for that run to complete.
Once the run's jobs list a `build` job that has not started, the script reads the list of runs again: a run of `$SHA` there completed with success ends the wait, and else the script takes the holder, the oldest one there queued or in progress that it has not waited on, since a successful `push` job of `$SHA` pushed its image, and a `build` job of `$SHA` that kept its image left its `push` job skipped.
The holder's build need not hold the group: a `build` job queued for a runner holds its commit's group, so when the script's own run is the oldest live run of `$SHA`, its own build holds the group while it waits for a runner, and the holder's waits behind it.
From the next round the script reads the holder's jobs instead of the list, and the success of the holder's `push` job, or its `build` job's success with its `push` job skipped, ends the wait with success, whatever the holder's own status, naming the holder and the job.
The end of either job without success, or jobs that list no `build` job, send the script back to the list.
While the run's jobs list no `build` job, none waits in the group yet, and the script reads the run alone, to tell whether it ended.
So each round reads the run's jobs and at most one more, the run, the list or the holder's jobs, except a round that reads the `build` job completed cancelled: that round reads the list again up to `MOVE_READS` times, `WAIT_SECONDS` apart, then the run it moves to once, if it moves to one.
