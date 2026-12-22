# Notes for the envoy listener release workflow

The derivations and the history of `.github/workflows/release-envoy-listener.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its step, its job or its key rests on, and the sections stand in the
order their comment blocks stood in the workflow file. A value's own arithmetic stays beside the
value, and a comment inside a `run:` body stays beside its command, in the workflow file.
In the text moved here, "this workflow" and "this file" refer to
`.github/workflows/release-envoy-listener.yaml`.

## What the push paths list, and why

Every file packages/envoy/docker/Dockerfile builds from: the Go module, the Dockerfile and its own
ignore file, Dockerfile.dockerignore, which BuildKit reads in place of the root .dockerignore
(packages/envoy/**), the web stage's frozen install (the root manifest, lockfile, patches and every
root workspace's package.json), the Bun pin that stage holds its own Bun to, the sources it builds
the SPA and the Go contracts from, and this workflow. A commit touching only one of them would
otherwise publish no image, so no pin could name it.
.github/scripts/check-image-trigger-paths.sh fails the build when this list misses a file the image
build reads. Of the envoy-infra module (packages/envoy/infra), which release-envoy-infra.yaml
releases, the image builds /usr/local/bin/envoy-infra from go.mod, go.sum and non-test Go sources.
The image's build stage makes a workspace of the Envoy and envoy-infra modules alone for that
build, and reads no go.work of the repository.
The root .dockerignore stays on the list
for the merge window's image (packages/envoy/docker/merge-window.Dockerfile), which this workflow
also builds from the root context and which has no ignore file of its own.

## Why only the newest waiting push builds, and why a dispatch is never replaced

One build at a time per ref, and of the pushes waiting in the group only the newest builds: the
default queue (no `queue:` key) keeps one run waiting and replaces it with the next arrival
(docs.github.com, "Control the concurrency of workflows and jobs"), and cancel-in-progress: false
never cancels the running one. A replaced run is cancelled having started no job at all, so it costs
no runner minute, and the push that replaced it holds its commit: what the replaced commit loses is
an image and a version number of its own, never its change (release-push.sh version counts every
commit since the newest tag, and packages/envoy/deploy/scripts/autodeploy.sh deploys the newest of
main's last 30 commits that has a published image, so the next release carries every older commit's
change). That sentence is this repository's one copy of the reasoning: the Confirm the version step
of release_publish, `.github/scripts/release-push.sh#restart)` and
.github/scripts/check-release-credentials.sh's rule 4 point to this section instead of restating it,
so the day autodeploy reads another number of commits there is one paragraph to correct.

Each `workflow_dispatch` is a group of its own, keyed on github.run_id, and is never replaced:
release-push.sh restart starts a dispatch when a run loses its version race, and a group keyed on
the ref alone would let a newer push replace that waiting restart and leave its commit in no release
— the state .github/scripts/check-release-credentials.sh rule 4 exists to prevent.

release_publish keeps its job-level `release-envoy-listener` group with `queue: max` as well: the
workflow-level group coalesces runs that have started no job, the job-level one serializes the jobs
of runs that have already built and pushed an image, and none of them is dropped.

## Why the workflow level permissions are empty, and the three kinds of job

Every job declares its own permissions (ref, targets, build, docker, docker_push,
merge_window_docker, merge_window_push, intake_receiver_docker, intake_receiver_push,
loadtest_docker, loadtest_push, image_index, merge_window_index, intake_receiver_index,
loadtest_index, attest, merge_window_attest, intake_receiver_attest, loadtest_attest,
release_build, dispatch_grant, release_names, release_publish); nothing runs under this
workflow-level default, so it stays empty rather than becoming an unreviewed grant to a job added
later with no block of its own.

The release is split into build jobs and credentialed jobs. build, docker, merge_window_docker,
intake_receiver_docker, loadtest_docker, release_build and dispatch_grant run the module's code and
every third-party module its builds link, so they hold no secret and no write scope (contents: read
alone), and each ends in a tripwire
(`release-push.sh no-credential`) that fails when a credential is reachable from it anyway. The
image legs hand their images over as OCI archives instead of pushing them.
docker_push, merge_window_push, intake_receiver_push, loadtest_push, image_index,
merge_window_index, intake_receiver_index, loadtest_index, attest, merge_window_attest,
intake_receiver_attest, loadtest_attest and release_publish
hold the credentials and run no dependency code: the push jobs run skopeo over the
archives the image legs hand over; the index jobs run `docker buildx imagetools` over the digests
those legs hand over; each attestation job runs one pinned action; release_publish only
release-push.sh, git, gh, jq, sha256sum, `docker buildx imagetools` and the pinned actions of its
steps. None of them restores a cache (`cache-mode: none`), and the deploy key is in the env of the
one step that pushes the tag. .github/scripts/check-release-credentials.sh counts packages: write
among the write scopes, so it refuses this shape's undoing.
release_names is the third kind: it holds the deployment's term list and no write scope, and runs
no dependency code. It checks the changelog entries release_build rendered for private names, and
release_publish releases only when it succeeded.

## The arguments of the one version computation

The arguments of the one version computation, shared by release_build (which decides the version)
and release_publish (which confirms it, --expect, inside the concurrency group): every notices
script changes an artifact this release publishes, and the target lists decide the archives, so they
take a patch release; packages/envoy/infra is excluded, since release-envoy-infra.yaml releases it
and no archive this workflow releases compiles it in. The image does, as /usr/local/bin/envoy-infra:
a push that changes only the module's files the image builds from publishes the image under its
commit and moves `latest`, as every push matching the push paths does, and cuts no legion-envoy-v
release.

## What the targets job reads and derives, and why it is a build job

The targets job reads the architectures the archives are built for: .github/go-release-targets.json,
the list the pull request's notices check reads too. A whole-tree checkout to read one tracked file
is more than the targets job needs, but it's what every other job of this workflow that reads the
tree (and the wider CI config) does regardless of how much of the tree it touches; a sparse checkout
in targets alone would be the inconsistency.

It also derives the image docker_push, image_index, attest and release_publish push, tag, attest or
read back, and with it the worker's `-merge-window` image, the receiver's `-intake-receiver` image
and the loadtest image. merge_window_push, merge_window_index and merge_window_attest handle the
worker; intake_receiver_push, intake_receiver_index and intake_receiver_attest handle the receiver;
loadtest_push, loadtest_index and loadtest_attest handle the loadtest image, which sits beside envoy
under the same owner and name (`ghcr.io/<repo>/loadtest`): it is derived from envoy's image by its
last path element, since repo-paths.sh has no key of its own for it.
The base name comes from $GITHUB_REPOSITORY (.github/scripts/repo-paths.sh), so moving the repository
to another owner or name moves all four images instead of leaving a literal in every job. It is
derived in targets and read everywhere else through its output because those jobs hold credentials
(contents, packages, id-token or attestations: write), and a job holding a credential runs no
script of this repository but release-push.sh (.github/scripts/check-release-credentials.sh). The
targets job holds contents: read alone, so it may run one - which makes it a build job, hence the
tripwire last, as in build, docker, merge_window_docker, intake_receiver_docker and release_build.

Each value is assigned to a variable first, never written as `echo "key=$(…)"`: a command
substitution inside echo's arguments cannot fail the step, since echo exits 0 whatever the
substitution did, so a refusal would publish an empty job output that every job above would read.

## Why build, docker and dispatch_grant restore go-envoy and save nothing

Every actions/setup-go step of this workflow sets `cache: false`. With its default cache it looks
for a go.sum at the repository's root, finds none (each module's go.sum is under its own
directory), warns `Restore cache failed: Dependencies file is not found in
/home/runner/work/legion/legion. Supported file pattern: go.mod`, and restores and saves nothing,
as it did in every job until this change (release_build's job 154156893844, for one). build, docker
and dispatch_grant restore go-envoy instead, before their first go command, since Go's module files
are read-only and a restore after one misses, and save nothing; one anchored setup-go step serves
all three, since the restore's key carries the Go version it sets up. release_build's own cache is
[go-agent-secrets](#go-agent-secrets-release_builds-own-go-cache).

go-envoy is .github/workflows/ci-caches.yaml's family, filled again on every push to main
([ci-caches.md](ci-caches.md#the-go-families-their-readers-and-their-runners)), and each of these
jobs asks for its newest entry with the key and paths the fill writes, which
.github/scripts/check-workflow-files.sh's rule 14 holds. It is the fill's build of the listener and
of the two test commands, so build's amd64 leg compiles only what changed since that fill, and
dispatch-grant finds 303 of its 304 packages and the smoke test 353 of its 495 there. go-envoy-test
holds 491 of the smoke test's 495, but its x86_64 entry is 1.3 GB: restoring it took 42 and 45 s,
against 6 s for go-envoy's, which left the smoke test 13 s to build. These jobs save nothing.
Measured in scratch runs 50050460593, 50053436377, 50055992913 and 50057852434, each job beside a
copy of itself as it was (restore + build step, against the build step with setup-go's default
cache; the docker rows time `go test -c` of the smoke test alone, the part a cache changes, and their
first sample is from a copy restoring go-envoy-test, so it is left out):

| Job | Before | After |
|---|---|---|
| build (amd64) | 38, 27, 38, 36 s | 7 + 13, 4 + 10, 6 + 17, 7 + 15 s |
| build (arm64) | 57, 43, 44, 47 s | 7 + 32, 7 + 33, 7 + 41, 5 + 25 s |
| dispatch_grant | 18, 24, 23, 19 s | 8 + 1, 6 + 1, 8 + 1, 7 + 0 s |
| docker's smoke test build (amd64) | 42, 41, 50 s | 6 + 13, 7 + 10, 6 + 11 s |
| docker's smoke test build (arm64) | 35, 26, 36 s | 3 + 21, 3 + 10, 5 + 21 s |

Which runs can write the entries these jobs read is
[the section below](#why-no-pull-requests-content-reaches-a-release-through-the-go-caches).

## Why no pull request's content reaches a release through the Go caches

| Job | Restores | Saves |
|---|---|---|
| build, both legs (ubuntu-24.04) | go-envoy | nothing |
| docker, each leg | go-envoy of the leg's runner | nothing |
| release_build | go-agent-secrets, by its exact key | go-agent-secrets, when that key missed |
| dispatch_grant | go-envoy | nothing |
| docker_push, merge_window_push, image_index, merge_window_index, attest, merge_window_attest, release_publish | nothing (`cache-mode: none`) | nothing (`cache-mode: none`) |

ref, targets, merge_window_docker and release_names run no Go.


A run restores the
entries of its own ref and of the default branch; a pull request's run saves under its merge ref,
`refs/pull/<n>/merge`, which only that pull request's re-runs read, and a merge group's run under
its own `gh-readonly-queue/main/…` branch, which main's runs do not read (docs.github.com,
"Dependency caching reference", "Restrictions for accessing a cache"). Only a run on main writes
main's scope, and only a run of push, workflow_dispatch, repository_dispatch, delete,
registry_package, page_build or schedule may: one of any other event, pull_request_target and
workflow_run among them, gets read-only access unless its workflow declares a write-capable
`cache-mode` (the same page, "Cache access for low-trust workflow triggers"). This repository's
pull_request_target and workflow_run workflows, private-names.yaml, quality-report-post.yaml and
image-candidate.yaml, declare none, and image-candidate.yaml's job sets `cache-mode: none`. So each
entry these jobs restore on main was saved by a run on main from one of those trusted events: the
fills of ci-caches.yaml, release_build itself (which runs on main alone, by the ref job, and so
reads and writes main's scope alone), or any other job such a run starts, with the dependency code
it runs, since a job may save under any key unless its `cache-mode` forbids it. build, docker and
dispatch_grant take go-envoy's newest entry by prefix, so they trust every such job, as
release.yaml's legion_build already does for go-daemon and release-envoy-infra.yaml's build for
go-envoy-infra; release_build takes go-agent-secrets by its exact key alone. Before this change
these jobs built with no cache at all. No entry is changed once saved (the same page, "`cache`
action usage").
The jobs that hold a credential restore and save nothing: each sets `cache-mode: none`, which
.github/scripts/check-release-credentials.sh's rule 1c requires, so what any entry holds reaches
the deploy key, the write token and the OIDC token by no path but the bytes a build job hands over,
which release_publish checks (release-push.sh handed).

## What the envoy archive holds, and why the binary is stamped

The build job's archive holds envoy-listener and THIRD_PARTY_NOTICES, the license of every Go module
the binary compiles in (scripts/go-third-party-notices.sh, run with the build's own GOOS and
GOARCH), which fails the build when one cannot be determined. The binary is stamped with this run's
commit (internal/buildversion's commit), as the image's binaries are
(packages/envoy/docker/Dockerfile's LEGION_COMMIT), so every NATS connection of a listener run from
the archive names its build (`legion@<commit>`), which legacy-subjects-gate.sh's census of
connections reads; -buildvcs=false records no other commit. Its Build envoy binary step reads the
stamp back from the binary and fails without it.

## Why the image is built one leg per platform

Each leg runs on a runner of its own architecture, so no build runs under emulation.
`docker` builds and smoke-tests Envoy.
`merge_window_docker` builds the conflict worker and `intake_receiver_docker` builds and smoke-tests
the standalone receiver from the same revision with the same builder settings. `loadtest_docker`
builds and smoke-tests the loadtest image (the Dockerfile's loadtest stage; "The loadtest image,
and its smoke test" below).
None pushes: each leg writes its image as an OCI archive and hands it over with its digest,
two artifacts per leg. docker_push, merge_window_push, intake_receiver_push or loadtest_push pushes
it on main.
Each leg hands its digest over as a file of its own because a matrix job output would retain only
one leg's value. The worker and receiver build, push and index jobs publish no Envoy image.
A worker or receiver build failure publishes no index for that image.
`release_publish` requires `merge_window_attest` and `intake_receiver_attest` to succeed, so any
failure or skip in the worker or receiver lane stops that run's `latest` move and
`legion-envoy-v*` release. The release carries the receiver's image as it carries the worker's,
and the receiver is deployed from the release, so a release whose receiver image has no
attestation is not published. The receiver lane runs on main exactly where the worker lane does
(intake_receiver_push has merge_window_push's `needs` and `if:`), so the gate stops no release
for a lane that had no reason to run. The loadtest build, push, index and attestation are
independent of Envoy's release, so a loadtest failure publishes no loadtest index and does not
stop Envoy publication.

## The loadtest image, and its smoke test

The loadtest image (dispatch://INFRA-7159) is the Dispatch load test's own image, which the run's
Job in `dispatch-scratch` runs. The command `cluster.sh run-job`
(`packages/envoy/loadtest/cluster/cluster.sh`) prints that Job, whose container runs
`/usr/local/bin/cluster.sh` from this image in in-cluster mode. The image is the stage named
loadtest of `packages/envoy/docker/Dockerfile`, on the same pinned Debian base as the listener
image, carrying `cluster.sh` and its manifests, `kubectl` and `jq` (each by a pinned version and a
checked sha256, per platform, as the worker image pins its tools), Debian's `postgresql-client`
(the psql the recall check's reference runs with), the static `loadgen` and
`fixturebuckets` the loadgen-build stage builds (cluster.sh's up runs no go in in-cluster mode),
and a non-root user. A stage of the listener Dockerfile, not a file of its own, so it shares that
Dockerfile's Go source stage and the `packages/envoy/**` push paths already cover it.

`loadtest_docker` builds it one leg per platform exactly as `docker` builds Envoy: a `load: true`
smoke image in a step of its own, so the smoke step runs the built image before the OCI archive is
built, and the archive build reuses that build's layers from the same builder; then the OCI archive
`loadtest_push` pushes on main. The smoke step, `.github/scripts/check-loadtest-image.sh`, runs
`loadgen --help`, `cluster.sh --help`, `kubectl version --client`, `jq --version` and `psql --version` in the built
image. Both help commands must exit 0 and print the expected text on stdout (`usage: loadgen`,
`cluster.sh run-job`). This checks that the binaries load and that `cluster.sh` can source
`/usr/local/common.sh`. The script is a file of its own, as the receiver's check is, to keep the
workflow under the workflow-files check's size limit. On a branch dispatch `loadtest_push` is
skipped and image-candidate.yaml pushes the archive as `loadtest:<sha>` once the run has ended, as
it does the listener's images.

## Why the builder sets provenance-add-gha to false, and its image

provenance-add-gha (true by default on the docker-container driver) stages $GITHUB_EVENT_PATH's full
JSON into any provenance predicate a build of the docker job computes, attached to the pushed image
or not. false keeps every build this builder runs — smoke and publish alike — free of that,
regardless of each build's own provenance setting. image= is the driver's own default BuildKit
image: ghcr.io/cybermonklabs/legion/ci, the copy of moby/buildkit:buildx-stable-1
(.github/ci-images.yaml).

## Why the smoke image is built in a step of its own

The docker job's smoke image build is a step of its own: what TestSmoke asserts is the container's
behaviour, so a slow build must fail nothing. Inside the test it spent 256.60–289.47 s of
`go test -timeout 5m` across ten runs while the five assertions measured 0.00 s each
(docs/solutions/testing/a-container-build-inside-go-test-spends-the-tests-deadline.md). The test
refuses to run without ENVOY_SMOKE_IMAGE rather than building one, so dropping that step turns the
lane red instead of restoring that budget silently. `load: true` is Docker's documented
test-before-push shape, and the only build form .github/scripts/check-image-trigger-paths.sh can
read. Same Dockerfile, context, builder and LEGION_COMMIT as the docker job's publish step, so each
leg smoke-tests the platform it hands over, natively, before docker_push pushes it, and the publish
step reuses this build's layers from the same builder: the job builds the image once.

## What the smoke test's 5-minute bound covers

5m bounds only what the test does: start both containers behind the test's own 60 s health wait, and
assert. The docker job pre-pulls nothing, so unlike `//packages/envoy/internal/smoke:smoke_test` in
ci.yaml's test-x86_64 legs, which pull the test images first, it also pulls NATS
(testnats.HubImage), unretried. The envoy-smoke job measured the test at 1.82 s, 3.16 s and 1.88 s,
and a loaded devbox at 2.2–20.7 s across four runs; the bound is deliberate headroom over those plus
that pull, not a build budget.

## What mode=min provenance attaches, and what the two env settings drop

Each image's publish step sets `provenance: mode=min`, which attaches a BuildKit SLSA provenance
attestation to each platform's archive; the push job pushes the archive whole, the attestation
manifest with it. Each image index carries its own legs' attestation manifests.
The deployment's verification reads it
(buildDefinition.externalParameters.request.root.request.args["vcs:revision"]) to map the pinned
digest back to the legion commit it was built from; provenance: false attached none. The builder's
provenance-add-gha=false, not this "min" level by itself, is what keeps this predicate free of the
GitHub Actions event. BUILDX_METADATA_PROVENANCE=disabled still drops the action's own copy of the
predicate from the job log's `##[group]Metadata` output, and DOCKER_BUILD_SUMMARY=false still drops
the separate build-summary artifact and page; neither affects what mode=min attaches to the pushed
image.

## Why the image build keeps no layer cache

The docker job keeps no BuildKit layer cache across runs. The Dockerfile passes LEGION_COMMIT (this
run's github.sha) into the build stage's `go build -ldflags` step, so every new commit runs the
build stage, and the web stage it copies from, again: a `mode=min` cache, which exports the final
stage's layers alone, would serve only a re-run at the same commit, while each main run would add
about 137 MB of Actions-cache entries (`mode=max` added about 1.6 GB) to a cache already past
GitHub's 10 GB limit. Not a registry cache either: any run holding `packages: write` can write a tag
main's attested build would read (GHSA-f2v9-hprr-32q3). Uncached, each leg takes 4.2-5.3 minutes
(docs/solutions/github/measure-a-build-cache-by-what-a-new-commit-invalidates-and-a-hit-by-same-run-job-reruns-pr2297.md).

## Why the image is pushed by a job of its own, and only on main

A job that runs dependency code holds no write scope, packages: write among them
(.github/scripts/check-release-credentials.sh): the docker legs run bun, go test and a Dockerfile
build of the whole module, and with packages: write any of that code could push to every package
this repository may write. So each leg exports its image as an OCI archive
(`outputs: type=oci`), records the digest of the archive's one manifest, and uploads both; a push
job that runs no dependency code downloads them and pushes the archive. The push jobs run only when
the ref job says the run is on main: a workflow_dispatch from another branch builds and smoke-tests
and pushes nothing, and .github/workflows/image-candidate.yaml pushes that branch's image once the
run has ended green (.github/ci-notes/image-candidate.md).

The job uses the runner's Skopeo to copy the archive to `<image>@<digest>` without a tag.
The credential check permits the runner's Skopeo but does not allow `./.github/actions/install-crane` in a job that holds credentials.
`--all --preserve-digests` copies the platform and attestation manifests and their index without changing their bytes.
Skopeo refuses an archive whose manifest does not match the destination digest.
The job tries the copy at most three times, waiting one second after the first failure and two seconds after the second.
The shell retries the whole copy because Skopeo 1.13.3 can replace a manifest-list upload error with a format-conversion error that its copy retry does not recognize.
Skopeo can report `manifest unknown` immediately after a successful copy, so the shell retries the read separately without copying again.
The job then reads the manifest back with up to two retries and refuses bytes whose hash differs from the expected digest.
On a digest mismatch, the log says `the registry holds sha256:<actual hash> at <image>@sha256:<expected hash>`.
Both operations remain within the ten-minute job limit.
The index job adds the tag only after the push and the digest check succeed.

## Why the digest artifact is not named legion-envoy

No artifact of the image legs may have a name that starts with `legion-envoy-`: release_publish
downloads `pattern: legion-envoy-*` into the release's assets, and release-push.sh handed refuses
anything there but the files the release ships. So the digests go as
`envoy-image-digest-<arch>`, `merge-window-image-digest-<arch>` and `intake-receiver-image-digest-<arch>`,
and the archives as `envoy-image-oci-<arch>`, `merge-window-image-oci-<arch>` and
`intake-receiver-image-oci-<arch>`. The repository's default retention
applies to all of them, so a re-run of a failed push job, of an index job or of one failed leg
still finds both legs'
artifacts (docs/solutions/github/an-artifact-a-later-job-reads-keeps-the-default-retention-so-a-re-run-of-failed-jobs-still-finds-it-pr2297.md);
the digest files are empty.

## What image_index does, and why it checks each digest

The four index jobs use the same steps, each with its own image name and artifact prefix.
Each joins its native manifests into a commit-tagged index and passes the index's digest to its
attestation job. `release_publish` reads only the Envoy index's digest, and requires `attest`,
`merge_window_attest` and `intake_receiver_attest` to succeed.
Each needs its image's push job, so it runs on main alone, once both legs are in the registry.
The index jobs hold `packages: write` and run no dependency code, but their inputs come from jobs that ran dependency code.
Each index job checks that the two build digests are SHA-256 digests with 64 lowercase hexadecimal digits before passing them to a command.
It checks the index digest the same way before passing it to the attestation job.
The jobs use the runner's `docker buildx imagetools`, so they do not check out the repository or set up a builder, and they restore no cache (`cache-mode: none`), as every job that holds a credential.

## What the image attestation proves, and why attest stays in this file

Each attestation job signs the index produced by its own image lane. The `envoy:<sha>` tag alone
cannot say which run published an image: any run that holds packages: write can move a tag, and
image-candidate.yaml tags a branch's image the same way. The attestation's Sigstore certificate carries this workflow file's
identity, ref and commit from the run's OIDC token, which no workflow edit can change, so a consumer
accepts a digest only when a run of this file on main built it:

```sh
gh attestation verify oci://ghcr.io/cybermonklabs/legion/envoy@sha256:… --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
```

and adds `--source-digest <the commit its tag names>` to pin the commit as well.
The worker and receiver images verify the same way at `ghcr.io/cybermonklabs/legion/envoy-merge-window`
and `ghcr.io/cybermonklabs/legion/envoy-intake-receiver`. The certificate
names the workflow whose job signed, so the attestation jobs stay in this file: moved into a called
workflow, they would name that file and every consumer's check would refuse them. The subject is
the image index's digest, which image_index, merge_window_index or intake_receiver_index writes
with `imagetools create` and a deployment pins; a per-platform manifest's attestation would not
verify against it. This statement is GitHub's, separate from the BuildKit provenance each image
leg attaches to its platform (`provenance: mode=min`), which the index carries. A branch dispatch
attests nothing: its attestation jobs skip with its push jobs, and the candidate image
image-candidate.yaml pushes for it carries no attestation, which the command above refuses.

## What release_build builds, and why it decides the version

release_build builds agent-secrets (packages/envoy/cmd/cipher) and the host helper
(packages/envoy/cmd/cipher-helper): the same legion-envoy-v* release also ships these for a host to
install with mise's github backend, in the layout its installer expects — bin/agent-secrets,
bin/agent-secrets-helper. A linux archive, `agent-secrets-<arch>.tar.gz` for each architecture the
envoy key of .github/go-release-targets.json names, holds both; a darwin archive,
`agent-secrets-darwin-<arch>.tar.gz` for each target .github/agent-secrets-client-targets.json
names, holds bin/agent-secrets alone, since the helper's build constraints admit linux only: a
laptop runs the CLI, never the helper.

release_build decides the release's version first and stamps the tag into each binary: `--version`
prints it and the helper's startup line carries it, which is how a restart onto a release is
checked. It runs outside release_publish's concurrency group, so two runs can decide the same
version; release_publish confirms the version against the tags inside that group before it tags, and
when another run took it first, publishes nothing and sees to it that a run releases this commit
("Confirm the version"). Like build and docker, release_build runs the module's code and holds no
write scope and no secret: whatever that code does to this VM never meets the deploy key, the write
token or the OIDC token, which release_publish holds on a VM of its own. Only main releases: a
workflow_dispatch from any other branch builds, smoke-tests and stops there, and
image-candidate.yaml pushes its `envoy:<sha>` image afterwards.

## release_build's time limit

release_build's limit was 10 minutes. In main's runs from 49936824673 to 50034098173 it ran 17
times and 6 of those hit the limit (jobs 153928634603, 153940834290, 154001273693, 154010812965,
154064222811 and 154243297746); the 11 that finished took 208 to 597 s. Attempt 1 of run
50034098173 (ee08e5c5, job 154243297746) was cancelled at 615 s in its Go build, and that commit was
released as legion-envoy-v40.7.0 only after a re-run (job 154269547398, 530 s). The checkout took
160 to 594 s, fold-notes 122 to 185 s and the Go build, with no cache, 126 to 174 s (the sections
below say why each was that long). In scratch run 50055992913, the job as it is now took 277 s with
no go-agent-secrets entry (checkout and fetch 36 s, fold-notes 18 s, the Go build 191 s, the save
9 s), beside 519 s for its copy as it was; in run 50057852434 it took 121 s on the entry run
50055992913 had saved (restore 13 s, Go build 31 s), beside 651 s for the copy as it was, past the
old limit. The limit is 15 minutes, about three times that cold run, which comes after every change
of the module files (about two a day): the Go build, the one step left that the change does not
shorten, varied from 126 to 210 s between the runs above.

## Why the release jobs fetch only the run's history and the release tags

actions/checkout with `fetch-depth: 0` fetches every branch and every tag
(`+refs/heads/*:refs/remotes/origin/*` and `+refs/tags/*:refs/tags/*`): 10,335 branches and 6,555
tags on 2026-12-17. That fetch took release_build 160 to 594 s in main's runs from 49936824673
to 50034098173, and release_publish 214 and 243 s in runs 50009796299 and 49997383722, against 6 to
35 s for the depth-1 checkouts of the same runs. Neither job reads more than the run's history and
the legion-envoy-v* tags:

- `release-push.sh version` (release_build's Determine next version, and release_publish's
  Confirm the version) reads the legion-envoy-v* tags (newest_tag, and pushed_tag's
  `git tag --contains HEAD`) and the commits from the newest one to HEAD, which release-bump.sh
  logs over the release's paths.
- `release-push.sh fold-notes` reads HEAD's tree, the commits HEAD holds that no lower
  legion-envoy-v* tag holds (group_commits), and for each fragment the commit in HEAD's history
  that added it (added_in_group).
- release_publish's Determine latest reads main as it is now and its history, which it fetches
  itself (`git fetch --no-tags origin main`). Its job holds the `release-envoy-listener` concurrency group from
  its first step, so Confirm the version reads the tags as they are inside the group.
  `release-push.sh tag` fetches the tags again (`git fetch origin 'refs/tags/*:refs/tags/*'`, the
  tags alone, which is what `--tags` adds without the remote's branches beside it) before it tags,
  and the two-build step reads the newest legion-envoy-v* tag merged into this commit.

So both jobs check out the run's commit at depth 1, as every other job of this workflow does, and
then run one identical step, one YAML anchor: it fetches the run's commit with `--unshallow` and
the legion-envoy-v* tags, with `--filter=blob:none`, which leaves out every file version but the
checkout's and makes the clone a partial one from there on. Every such tag is fetched, also one on a
commit after this run's (as on a re-run of an older run), as the full fetch gave them, so the version
step bumps from the same tag. Two steps can read an old file version, and each fetches the few it
reads from the same anonymous remote: fold-notes' rename check (`git diff-tree -M`, for a fragment
its release added) fetches the deleted files of that commit (release-push.sh, added_in_group), as
release.yaml's legion_build has done since it cloned with `filter: blob:none`; and Tag release's
`git push`, when main moved past the run's commit so that no tag the remote holds is on its line,
sends the commits since the nearest ref it holds and fetches their files to do so. The checkout
itself keeps its files: with `filter: blob:none` on
the checkout, git fetched the 35,901 files of the commit after the depth-1 fetch, which took 47 s
of a 51 s checkout in scratch run 50050460593 against 6 to 35 s for the depth-1 checkouts above.
`release-push.sh tag` used to run `git fetch --tags origin`, which fetches the remote's refspec
beside the tags: actions/checkout sets that refspec to every branch, so in a clone of one history it
would have fetched the 10,335 branches (78.6 s from a devbox).

In scratch runs 50055992913 and 50057852434 on 2026-12-17, each job beside a copy of itself as it
was: release_build's checkout and fetch took 30 + 6 and 29 + 6 s against 211 and 249 s for the full
checkout, and release_publish's took 8 + 4 and 27 + 5 s against 243 and 267 s, after which its
Determine latest fetch, Confirm the version and `release-push.sh tag` took 1, 0 to 1 and 5 s. Both
shapes' version steps bumped legion-envoy-v40.7.0 to 40.7.1. From a devbox at ee08e5c5 the narrow
fetch took 5.7 to 7.1 s and brought all 7,211 commits of HEAD and every legion-envoy-v* tag, against
126.6 s for every branch and tag without old file versions and 69.1 s for this history with them.

## Why the version is read first, before setup-go

release_build reads the version first, before setup-go: no dependency code has run and no cache has
been restored when the tags are read. release-push.sh version releases again a tag an earlier
attempt pushed for this commit (`tagged`, which refuses a tag that is not legion-envoy-vX.Y.Z) and
otherwise bumps from the newest legion-envoy-v* tag. $LEGION_ENVOY_VERSION_ARGS is expanded unquoted
on purpose: it is the argument list, split on its spaces.

## Which changelog entries the release renders

release_build renders this release's own changelog entries, which release_publish writes into the
GitHub release's body. A fragment stays under packages/envoy/.changes/unreleased/ after the release
that ships it, so fold-notes renders the ones this release's own commits first added, which are the
ones its tag will hold. A release no fragment belongs to renders no file, and the `notes` line
fold-notes prints says which of the two it was, since release_publish cannot look into the artifact
before it downloads it.

fold-notes finds each fragment's adding commit with one path-limited walk of HEAD's history, 1,499
walks on 2026-12-17, since every fragment a release shipped stays; that took release_build 122 to
185 s in main's runs above. It now writes HEAD's commit graph with changed-path filters first, so
each walk skips the tree diff of a commit that touched no such path (release-push.sh, fold-notes;
one fragment's walk over 2,285 commits diffed the trees of 35, by git's trace2 `bloom` statistics).
In scratch runs 50055992913 and 50057852434, where a step before fold-notes wrote the graph, fold-notes
took 18 and 20 s, against 144 and 177 s in the same runs' copies of the job as it was, and in run
50073475709, where fold-notes writes it itself, 20 s; all rendered the same file (sha256
2c7a34ac…). In that run release_publish's Determine latest fetch took 1 s and `release-push.sh tag`
5 s, ending with origin/main the clone's one remote-tracking ref and 6,555 tags.

## go-agent-secrets, release_build's own Go cache

No fill builds cmd/cipher and cmd/cipher-helper for linux/amd64, linux/arm64, darwin/amd64 and
darwin/arm64 with CGO_ENABLED=0, and go-envoy-test's objects are linux/amd64's with cgo, which every
package that reaches `net` keys apart, so that entry would bring release_build its modules, about
10 s of downloads, for a 1.3 GB restore. So release_build keeps go-agent-secrets of its own. The key
is the Go version and the hash of every file that decides the build's modules and targets: the root
go.work and go.work.sum, each workspace module's go.mod and go.sum, scripts/go-third-party-notices.sh
and the go.mod and go.sum of tools/pinned/go-licenses, the module it builds go-licenses from, and
the two target lists. release_build restores it by that exact key alone and saves it only when the
key missed, after deleting the module zips no build reads (`go-cache-working-set.sh zips`, as the
fills do;
[ci-caches.md](ci-caches.md#why-the-fills-delete-the-module-zips)). A restore by prefix would carry
every earlier module version into each new entry
(docs/solutions/github/only-main-saves-an-actions-cache-restore-and-save-steps-gated-on-the-ref-because-cache-mode-takes-no-expression-INFRA-584.md,
rule 4). The key's files changed in 27 commits of main on 12 of the 14 days before 2026-12-17
(`git log --first-parent --since=2026-12-03 --until=2026-12-17 ee08e5c5 -- <the key's files>`), so
the family takes about two cold builds and two new entries a day, each of 449,088,363 bytes (scratch
run 50055992913's save, after it deleted 79 module zips, 122 MB). No job deletes the entry a new key
replaces: it stays until GitHub's 7-day idle eviction, up to about 13 entries and 5.8 GB, and it is
read by no run again, so at the repository's limit it is among the first GitHub evicts
([ci-caches.md](ci-caches.md#the-cache-footprint-on-main-and-the-storage-limit)). Which runs can
write it is [above](#why-no-pull-requests-content-reaches-a-release-through-the-go-caches).

## Why the agent-secrets archives are static and wrapped in one directory

CGO_ENABLED=0 matches the existing agent-secrets builds (packages/envoy/docker/Dockerfile,
packages/daemon/docker/worker.Dockerfile): without it, a same-arch build (amd64 on release_build's
ubuntu-24.04 runner) links dynamically against the runner's glibc instead of producing a static
binary. Each archive is wrapped in one top-level "agent-secrets" directory (agent-secrets/bin/...)
rather than bin/... directly: mise's github backend auto-strips exactly one leading directory from
an asset shaped like that, so the installed tree still ends up bin/agent-secrets (and
bin/agent-secrets-helper on linux); a bare bin/... top level would itself be the one directory mise
strips, flattening the binaries to the install root instead. agent-secrets/THIRD_PARTY_NOTICES,
beside bin/, is the license of every Go module the archive's binaries compile in
(scripts/go-third-party-notices.sh, run with the build's own environment), and fails the build when
one cannot be determined.

## What dispatch_grant renders, and why it is a build job of its own

dispatch_grant renders dispatch-grant.json, the NATS grant of Dispatch's user at this commit:
natsgrant.Dispatch for the machine id `dispatch`, as packages/envoy/cmd/dispatch-grant/main.go
writes it, whose package comment gives the document's shape. It hands the document over as the
artifact `legion-envoy-dispatch-grant`, which release_publish's `pattern: legion-envoy-*` download
puts among the release's assets beside the archives, and release_publish puts it on the release
with them: the hand-over check names it, SHA256SUMS sums it and the release step uploads it, all
before the release is published, and its release steps run only once dispatch_grant succeeded
("Confirm the version"). So a run that started after this job was added publishes no release
without it. A run keeps the workflow it started with, so a run already in flight when the job was
added, or a re-run of one, can still publish a release without it. The deployment repository is to
read it to check, before it moves Dispatch to a release, that the grant Dispatch's user needs there
is inside the grant its broker gives that user.

The document is the module's own code run, so dispatch_grant is a build job: contents: read alone,
no secret, and the tripwire last. It is a job of its own rather than a step of release_build,
whose limit it would share: release_build took 2 min 6 s, 2 min 23 s and 6 min 56 s in
main's runs 47651135877, 47642134779 and 47635154283 (2026-12-06). dispatch_grant runs after
release_build succeeds and chooses a release, as release_names does, so a run that cuts no release
renders no document. Its `if:` calls `always()` and tests release_build's result before reading
its skip output, as check-release-credentials.sh's rule 5 requires with a skippable ancestor.
A published release that lacks the document gets it from
.github/workflows/dispatch-grant-backfill.yaml, rendered at its own commit
(.github/ci-notes/dispatch-grant-backfill.md).

## What release_names checks

release_names uses .github/actions/private-names-release-notes on the rendered changelog
if release_build produced one. Its own `release` Environment supplies the term list without
putting it in the build job. release_publish needs release_names, and its release steps run
only when it succeeds. `latest` still moves, since the image carries no changelog.

## What release_publish does, and what it runs

release_publish moves `latest` and, when release_build decided a release, publishes it: confirms the
version against the tags inside the concurrency group, checks what build, release_build and
dispatch_grant handed over, writes SHA256SUMS, tags the commit, attests the host binaries, creates
the GitHub release, tags the release's own Envoy index with the version and dispatches ci.yaml's
two-build job at the tag beside the release before it.
When another run took the version first, it publishes nothing and sees to it that a run releases
this commit ("Confirm the version"). It runs no Go, no bun and no built binary, only
release-push.sh, git, gh, jq, sha256sum, `docker buildx imagetools` and the pinned actions of its
steps, so the scopes and the deploy key it holds never meet the code the build jobs run.

## What release_publish needs, and when it runs

docker_push and image_index publish the immutable `envoy:<sha>` index in parallel with the release
jobs, outside release_publish's group; release_publish serializes only moving tags and releases.
Only main pushes, moves `latest` or cuts a `legion-envoy-v*` tag and release: a workflow_dispatch
from any other branch builds and smoke-tests its images and stops there, and image-candidate.yaml
pushes its `envoy:<sha>` image once the run has ended green. release_publish requires attest,
merge_window_attest and intake_receiver_attest to succeed. The release's own Envoy, merge-window
and receiver indexes therefore have GitHub build-provenance attestations before its
`legion-envoy-v*` tag and release are published.
A failure or skip in any of the three chains skips release_publish, so that run moves no `latest`
tag and publishes no release. Any index already pushed stays in the registry. A rerun of failed
jobs or a later run on main can release the commit. Once the three attestations succeed, `latest`
moves whatever
release_build did;
the release steps run only on its success, release_names' and dispatch_grant's, and once
"Confirm the version" finds no other run took the version. release_publish needs targets too: it
holds contents: write, the deploy key and the rest, so it runs no script to derive the image it
tags and reads back, and takes it from targets' output, which `needs` carries only to a job naming
targets directly.

`latest` is not covered by this own-release guarantee. Determine latest can select a newer run's
index before that run attests it. The walk checks tag existence only; this change provides no
attestation check for consumers of `latest`.

## Why release_publish queues every run

release_publish runs one at a time, and every run's turn comes: `queue: max` keeps up to 100 jobs
pending in the group, first in, first out, where the default keeps one and cancels it for the next
(docs.github.com, "Control the concurrency of workflows and jobs"). A job joins the queue when the
jobs it needs end, not in commit order, so with the default an older commit's job could cancel a
newer one's, leaving that commit in no release and its run merely cancelled; "Confirm the version"
also leaves a commit to a later run, which must then come to its turn. Its "Determine latest" step
walks forward through already-published commits for `latest`, and release_build bumps the version
from the last tag to HEAD.

## What each scope of release_publish is for

In release_publish, packages: write moves the `latest` tag to the newest already-published image
(`docker buildx imagetools create`, in Advance latest image) and tags the release's Envoy index with
its version (Tag the Envoy image with the release version); contents: write creates and uploads
the GitHub release (`release-push.sh release`); id-token and attestations: write are for the
agent-secrets provenance attestation, and attestations: write also lets the version step read the
index's attestation; actions: write lists this workflow's runs and starts a new one
when another run took the version (`release-push.sh restart`), and lets the Fill the cache of the
earlier Dispatch builds with this release step dispatch ci-caches.yaml, and the Run the two-build
job at this release step dispatch ci.yaml, with `gh workflow run`. The
git tag push uses the deploy key, held only by the "Tag release" step's env, not any of these
scopes.

## How Confirm the version decides, and what a lost race does

release_build decided the version outside release_publish's concurrency group, from the tags as they
were then. Inside it, with the tags the job fetched at its start, the same computation must give the
same version (or the tag an earlier attempt pushed for this commit), and only then do the release
steps after it run (`release`). When another run took the tag first, release-push.sh version
--expect says so in a notice and exits 3 when nothing of this commit is left to release, or 4 when
this commit is in no release yet. Either way release_publish publishes nothing, and on 4
release-push.sh restart sees to it that a run releases the commit: a later run on main that holds it
and has not finished, or a new run it starts on main by workflow_dispatch, which decides the version
again from the tags as they are then. A workflow_dispatch made with release_publish's GITHUB_TOKEN
creates a run, unlike most events that token causes (docs.github.com, "Triggering a workflow from a
workflow"), and on main that run's release_build and release_publish run as a push run's do;
actions: write is what lets the token make it. Each loss means another run published a release
between this run's release_build and its release_publish, so a chain of started runs ends once
releases stop landing; the bound only ends a chain a fault keeps alive: a started run gets
lost_races + 1, and the one that loses with lost_races 3 fails instead of starting a fourth, naming
the command a person runs. A commit release_publish leaves to another run loses an image and a
version number of its own, never its change:
.github/ci-notes/release-envoy-listener.md#why-only-the-newest-waiting-push-builds-and-why-a-dispatch-is-never-replaced
says why, and is the one copy of that reasoning. The run release-push.sh restart starts is a
workflow_dispatch, a concurrency group of its own, which no newer push replaces while it waits.
$LEGION_ENVOY_VERSION_ARGS is expanded unquoted on purpose, as in release_build.

## What the hand-over check names and writes

build and release_build choose the archives' bytes, and hand over only them and the version;
dispatch_grant chooses the bytes of dispatch-grant.json, and hands over only that file.
release_publish names the files itself, the archives from that version and its own checkout of the
target lists, and dispatch-grant.json as it is; release-push.sh handed refuses a version that is
not X.Y.Z and an artifact that is not exactly those files, each a regular file, and prints the tag.
SHA256SUMS is then written over them, and the tag and the explicit lists go to the later steps: the
host binaries' archives are the attestation's subjects, every handed file and SHA256SUMS the
release's files.

## Why the Envoy image carries its release version

A pin reader that follows the image's releases, such as the deployment repository's Renovate check,
needs a tag that sorts by release and that names the release's own index, the digest that attest
attested. The commit tags name that index but do not sort. `latest` sorts by nothing and names
another digest: Advance latest image writes a new index with the `org.opencontainers.image.revision`
annotation, whose digest differs from the attested index even though it lists the same platform
manifests, and that new index has no attestation.

So once the GitHub release of `legion-envoy-vX.Y.Z` exists, Tag the Envoy image with the release
version tags `envoy:X.Y.Z` on this run's attested index, as release.yaml's worker_image_release tags
the worker image: it verifies the index's attestation, makes the tag with `--prefer-index=false`,
which with one source writes a copy of the source's manifest rather than a new index, and fails
unless the tag names that same digest. It tags only the index this run built and attested, never a
newer one that Determine latest picked, so `envoy:X.Y.Z` is the build of the commit
`legion-envoy-vX.Y.Z` names. The merge-window image gets no version tag: its pin follows the commit
of the Dispatch release it is paired with, not a release order of its own. `latest` and its
annotation stay as they are for their readers. A failure of this step leaves the release whole. A
failed attestation check comes before any registry write, so this attempt writes no version tag,
though one that an earlier attempt of the same release wrote stays. From `imagetools create` on, a
failure can leave the tag written: a client error after the registry accepted the write, a failed
read-back, or a digest mismatch, which leaves the tag naming another digest.

## Why release_publish dispatches the Dispatch builds of ci-caches.yaml

The release just tagged is the previous build every merge group and train from now on
resolves for the release-comparison targets of ci.yaml's test-x86_64 legs, and those legs only
restore it: the fill of this push in .github/workflows/ci-caches.yaml ran before the tag existed
and built the release before. So the
step asks ci-caches.yaml on main to fill the Dispatch builds alone (`only: dispatch-builds`). A
workflow_dispatch made with release_publish's GITHUB_TOKEN creates a run, and actions: write lets
the token make it. Plain gh, as release_publish runs no script but release-push.sh
(check-release-credentials.sh rule 1). A refused dispatch costs builds, not the release, so it warns
and the job goes on.

## Why release_publish pushes the release-pin branch

The cacheable two-build test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test runs
beside the release that packages/envoy/scripts/dispatch-build-pins.txt pins as
PREVIOUS_RELEASE_COMMIT, built by Bazel from that commit, so Bazel reuses its result while nothing
it reads changes. A release must move that pin, or the test keeps pairing each change with an older
release. So the Tag release step, after it pushes the tag, runs `release-push.sh push-pin <tag>`:
it writes the one commit that moves the line to this release's commit, on that commit, force-pushes
it to the branch release-pin with the same deploy key, and reads the branch back. It first reads
what main pins: where main already pins a commit this release's commit is an ancestor of (a re-run
of an older release's job after the pin pull request merged and its branch was deleted), push-pin
pushes nothing and says so in a notice. Then it reads what the branch pins: where the branch's head
is the pin commit of a later release (the commit `release-push.sh pin-commit` gives the
legion-envoy-v* tag that names the commit it pins), it leaves the branch there. Any other head,
one nobody's release job wrote among them, is replaced. So the pin never moves back.

One branch for every release, moved to each: a branch for each tag would leave a branch behind for
every release nobody merged in time, and the pull requests from them would conflict with each
other. INFRA's controller opens or updates the one pull request from release-pin (INFRA-7803's
spec, "Who moves the pins"); no workflow opens it, because GitHub starts no workflow run for a pull
request opened with GITHUB_TOKEN, so such a pull request could never pass its own checks. The
commit is written with the release commit's own dates, a fixed author and no signature, so the
commit for a release is one value, which `release-push.sh pin-commit <tag>` prints with no key, and
a refused push is an ::error:: naming the head the branch holds instead. The title's type is `ci`,
which release-bump.sh does not count, so merging that pull request cuts no release of its own.
Each pin commit sits on its own release commit, so one race leaves a conflict: when a release's
commit reaches main before the open pin pull request merges, and that release's job pushes the
branch after the merge, the new pull request moves the pin from the old value against main's newer
one and conflicts; the next release whose commit comes after the merge writes a clean one.

No ruleset protects release-pin, so anyone with push access can move it between releases. The
rule for whoever opens or updates the release-pin pull request: do so only when release-pin's head
equals `release-push.sh pin-commit <the newest legion-envoy-v* tag>` (the first of `git tag --list
'legion-envoy-v*' --sort=-v:refname`), run in a clone that holds the tags; otherwise report the
head and leave the pull request alone.

The pin push shares the one step that holds the deploy key, so it adds no step with a credential.
check-release-credentials.sh rule 1 names it beside push-tag as a push that step may make, and
refuses any other command there but release-push.sh tag and an echo of a ::warning:: line. Its
merge reruns the tests that read the pin once; the merge group keeps no guard that refuses a stale
pin. Until it merges, the scheduled run's
dispatch_twobuild_newest_release_test still compares main with the newest release in its history,
uncached, and the release dispatch below compares the release with the one before it. A refused
pin push warns and leaves the release whole: the step goes on past push-pin's ::error::, so the
cache fill, the attestation and the GitHub release still run, and a re-run of the job writes the
same commit and pushes it again.

## Why release_publish dispatches the release comparison at the tag it pushed

The deployment repository moves Dispatch from the release its server runs to the next one only
on a proof that the two builds serve one database and one message bus side by side: a ci.yaml run
at the new release's commit whose two-build tests passed with the earlier release as their
previous build. The merge group's run seldom is that proof: those tests run only when Bazel reached
one of them from the group's change, and they pair the change with the newest release at
the group's base, which can be older than the release before.
So once the release is published, the step reads the release before it, the newest
legion-envoy-v* tag in the history of this commit that does not name this commit, and runs `gh
workflow run ci.yaml --ref <the tag it pushed> -f two-builds-previous=<that release's commit>`. The
run is at the release's own commit and selects every `release-comparison` target.
Only `targets` and `test-x86_64` start; no aggregate ci-ok verdict is owed.
A workflow_dispatch made with release_publish's
GITHUB_TOKEN creates a run, and actions: write lets the token make it, as for ci-caches.yaml
above. It is the job's last step and runs once the release step succeeded, also when the
changelog step after that failed: a refused dispatch fails the step, naming the command a person
runs, since no other run will hold the proof for this release, and the release it published stays
whole. The first release has no release before it, so the step only warns there.

## What the host binaries' attestation proves, and how to verify it

Build provenance for the host binaries a mise pin installs, linux or darwin, which the release step
uploads exactly. `--repo` alone accepts an archive any workflow of this repository attested, so the
check pins the signer as docs/kubernetes.md ("Pin by digest, never by tag") does:

```sh
gh attestation verify agent-secrets-<asset>.tar.gz --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
```

and adds `--source-digest <the legion-envoy-v<version> tag's commit>` to pin the commit as well. The
attest step of release_publish runs after "Tag release", so a run whose tag step refuses (the tag
already names another commit) leaves no attestation for archives no release carries.

## How the changelog is written into the release body

release_build's entries become the release body's one "## Changelog" section, below the fixed
sentence the release step writes. release-section replaces a section that heading already holds, and
says there why the write is a replace and not an append. The artifact holds the one file fold-notes
wrote, under the name release_build gave it, `envoy-release-notes`.

## The receiver image

Native amd64 and arm64 jobs build the standalone receiver Dockerfile, list its files, check its entrypoint and run `--help`.
They hold only read permissions, export OCI archives with provenance and end with the credential tripwire.
The main-only push jobs reuse the data-only archive push steps.
The index job joins the two verified digests at `${envoy_image}-intake-receiver:<sha>` and the attestation job records that index.
Neither credentialed job checks out or runs repository code.
The branch image candidate workflow handles the receiver archive alongside the other Envoy images.
