# Notes for the envoy listener release workflow

The derivations and the history of `.github/workflows/release-envoy-listener.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its step, its job or its key rests on, and the sections stand in the
order of the `# why:` lines that first name them in the workflow file. A value's own arithmetic
stays beside the value, and a comment inside a `run:` body stays beside its command, in the
workflow file.
In the text moved here, "this workflow" and "this file" refer to
`.github/workflows/release-envoy-listener.yaml`.

The budgets dispatch://INFRA-1545 gave that file's jobs and retried steps are derived here as
well. The file reached the size limit `.github/scripts/check-workflow-files.sh` holds every
workflow file to once its downloads were retried, so the arithmetic of each budget stays on the
line it sizes and the reasoning behind it is here, as `.github/ci-notes/README.md` says.

## What the push paths list, and why

Every file packages/envoy/docker/Dockerfile builds from: the Go module and the Dockerfile
(packages/envoy/**), the web stage's frozen install (the root manifest, lockfile, patches and every
root workspace's package.json), the Bun pin that stage holds its own Bun to, the sources it builds
the SPA and the Go contracts from, the context's .dockerignore, and this workflow. A commit touching
only one of them would otherwise publish no image, so no pin could name it.
.github/scripts/check-image-trigger-paths.sh fails the build when this list misses a file the image
build reads. The envoy-infra plugin's module (packages/envoy/infra) is no input of the image or of
this release's binaries, and release-envoy-infra.yaml releases it.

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
merge_window_docker, merge_window_push, image_index, merge_window_index, attest,
merge_window_attest, release_build, dispatch_grant, release_names, release_publish); nothing runs
under this workflow-level default, so it stays empty rather than becoming an unreviewed grant to a
job added later with no block of its own.

The release is split into build jobs and credentialed jobs. build, docker, merge_window_docker,
release_build and dispatch_grant run the module's code and every third-party module its builds
link, so they hold no secret and no write scope (contents: read alone), and each ends in a tripwire
(`release-push.sh no-credential`) that fails when a credential is reachable from it anyway. The
image legs hand their images over as OCI archives instead of pushing them.
docker_push, merge_window_push, image_index, merge_window_index, attest, merge_window_attest and
release_publish hold the credentials and run no dependency code: the push jobs run skopeo over the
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
and nothing this workflow publishes compiles it in.

## What the targets job reads and derives, and why it is a build job

The targets job reads the architectures the archives are built for: .github/go-release-targets.json,
the list the pull request's notices check reads too. A whole-tree checkout to read one tracked file
is more than the targets job needs, but it's what every other job of this workflow that reads the
tree (and the wider CI config) does regardless of how much of the tree it touches; a sparse checkout
in targets alone would be the inconsistency.

It also derives the image docker_push, image_index, attest and release_publish push, tag, attest or
read back, and with it the worker's image, the same name with `-merge-window` appended, which
merge_window_push, merge_window_index and merge_window_attest push, tag and attest, from
$GITHUB_REPOSITORY (.github/scripts/repo-paths.sh), so moving the repository to another owner or
name moves both images with it instead of leaving a literal in every job that names one. It is
derived in targets and read everywhere else through its output because those jobs hold credentials
(contents, packages, id-token or attestations: write), and a job holding a credential runs no
script of this repository but release-push.sh (.github/scripts/check-release-credentials.sh). The
targets job holds contents: read alone, so it may run one - which makes it a build job, hence the
tripwire last, as in build, docker, merge_window_docker and release_build.

## The jobs' budgets

Every job keeps `main`'s limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`): `targets` 10 minutes, `build` 10 minutes, `docker`
80 minutes, `merge_window_docker` 20 minutes, `release_build` 10 minutes, and `release_publish`
10 minutes. Each retried step carries its own `timeout-minutes` fitted inside its job's limit less
the job's other measured work (and `STEP_TIMEOUT_MINUTES` where it reaches
`.github/scripts/gh-read.sh`).

In `docker`, each build step's own retry arithmetic adds its measured build maximum (234 s for the
smoke build over runs 43834530574 to 43983059481; 25 s for the publish build in job 141248134998)
to the longest single ladder of packages/envoy/docker/Dockerfile, 5 x (600 + 5) + 150 = 3175 s:
`234 + 3175 = 3409 s -> 57 min` and `25 + 3175 = 3200 s -> 54 min`. Both fit inside `docker`'s
80-minute limit less its other measured work.

`release_build` keeps `main`'s 10-minute limit. Its longest measured run, 436 s, leaves 2 minutes for
most of its six retried steps and 3 to 5 minutes for the changelog and build steps, so five take
their floors (`.github/ci-budgets.md#the-budgets-note`): 3 minutes for the version read, the changie
install and the tripwire, 4 for the changelog and 7 for the agent-secrets build. The Go module
download, which no run has measured, takes the most that fits, 2 minutes.

In `merge_window_docker`, the tripwire step shares the `&image_credential_tripwire` anchor with
`docker` (`timeout-minutes: 18` and `STEP_TIMEOUT_MINUTES: 18`, cut to fit `merge_window_docker`'s
20-minute limit less 95 s of other measured work).
`docker_push` and `merge_window_push` have no line above: each downloads its leg's two artifacts,
logs in to ghcr.io and pushes the archive with skopeo, and no step of either holds a call of
`.github/scripts/ci-retry.sh`, so each carries 10 minutes. Their `skopeo copy` and
`skopeo inspect` retry in a shell loop of their own rather than through retry_fetch, three
attempts each, 1 s and 2 s apart and with no bound on an attempt (main's #6850 and #6917, [the
push](#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main) says why), so no ladder of
this note's arithmetic prices them, and dispatch://INFRA-6158 holds them, as it holds the same
calls of .github/workflows/image-candidate.yaml.

A step that runs `.github/scripts/release-push.sh` has an arithmetic charge of 56 minutes, the
whole minute above its seven syntactic `leak_guard` call sites' 7 x 475 = 3325 s.
A step that runs it twice has a charge of 2 x 3325 = 6650 s -> 111 minutes.
These are conservative budget charges, not counts of observed fetches; each step's key is
fitted inside its job by `.github/ci-budgets.md#the-budgets-note`.

Each such step sets STEP_TIMEOUT_MINUTES to its own `timeout-minutes` in its `env:`, whichever of
the script's commands it runs: `restart`, `release` and `release-section` make their GitHub calls
through `.github/scripts/gh-read.sh`'s gh_wait_reset, which waits out a spent API budget only
within the nearer of the job's limit and the step's, and `.github/scripts/check-workflow-files.sh`
refuses a step with a limit of its own that reaches gh-read.sh and passes none
(dispatch://INFRA-1545, round 55). The entries carry no comment in the workflow, which stood close
to that check's 64,000-byte limit when they were added; this paragraph is theirs.

## The retried install and module downloads

The workspace install of the `build` and `docker` jobs retries: five bounded attempts through
`.github/scripts/ci-retry.sh`, the last starting 150 s after the first.
Each attempt is bounded at 180 s (dispatch://INFRA-1545): this install measured 20.70 s cold on a
pod, against at most 11 s over 180 observations in the 20 most recent successful ci.yaml push runs
on main.

Each job that compiles Go downloads the modules it builds once, in a step of its own before the
first build, and retries that download, so the build itself reads the module cache and never the
proxy (dispatch://INFRA-1545, R1 and its D1: the retried unit is the download, never the build).
180 s per attempt: a cold `go mod download` of packages/envoy (an empty module cache, this
repository at this commit) measured 77 s on 2026-11-07, and the slowest cold run measured
anywhere in this repository is packages/envoy/infra's 113 s, so the bound is 1.6 times that
slowest measurement. It can be that tight where a tarball fetch's could not: an attempt the bound
kills leaves what it fetched in the module cache, and the next attempt resumes from there.

- `build`'s download is of the module its build compiles.
- `docker`'s is of the modules the smoke test compiles. The arm64 leg restores no module cache,
  so that leg's download is the cold one.
- `release_build`'s runs on the same condition as that job's builds, and is one call: every
  binary that job ships is a command of packages/envoy, and the cross-builds read that one module
  graph whatever GOOS and GOARCH they set. That job holds `contents: read` and no secret, so it is
  a build job like any other and the retry belongs in it; `.github/scripts/check-release-credentials.sh`
  pins the command set of the credentialed `release_publish`, not of this one. It restores no
  module cache, so the cold figure is the one every run pays.

## What the envoy archive holds, and why the binary is stamped

The build job's archive holds envoy-listener and THIRD_PARTY_NOTICES, the license of every Go module
the binary compiles in (scripts/go-third-party-notices.sh, run with the build's own GOOS and
GOARCH), which fails the build when one cannot be determined. The binary is stamped with this run's
commit (internal/buildversion's commit), as the image's binaries are
(packages/envoy/docker/Dockerfile's LEGION_COMMIT), so every NATS connection of a listener run from
the archive names its build (`legion@<commit>`), which legacy-subjects-gate.sh's census of
connections reads; -buildvcs=false records no other commit. Its Build envoy binary step reads the
stamp back from the binary and fails without it.

<a id="the-build-steps-whose-notices-script-the-gate-does-not-read"></a>

## The build steps and the go-licenses install their notices script retries

`Build envoy binary`, in `build`, and `Build agent-secrets binaries`, in `release_build`, each run
`scripts/go-third-party-notices.sh`, the first once and the second once for each archive it packs.
The script installs go-licenses through `.github/scripts/ci-retry.sh` at the 180 s module bound,
5 x (180 + 5) + 150 = 1075 s, and only where its `$tool` is not already executable; the tool's
directory is named by the go-licenses version and the host's Go version, not by the GOOS or
GOARCH the packages target, so every call after the first finds that build and fetches nothing,
and each step waits for one ladder. Each budget is derived by hand: the ladder beside the
step's measured duration, which holds its builds, over the 20 successful runs of this workflow
created from 2026-11-20T23:00Z to 2026-11-21T08:25Z.

- `Build envoy binary`: 54 s at most over its 40 runs, both legs (job 136709424404 of run
  44857506208, the arm64 leg); retry arithmetic `54 + 1075 = 1129 s -> 19 min`, cut to 8 minutes
  inside `build`'s 10-minute limit.
- `Build agent-secrets binaries`: 172 s at most over its 12 runs (job 136751939257 of run
  44873151474); retry arithmetic `172 + 1075 = 1247 s -> 21 min`; inside `release_build`'s
  10-minute limit it takes its floor, its 7-day maximum of 186 s (job 142308611795) plus the
  188.9 s ladder of a Go module download -> 7 minutes.

## Why the image is built one leg per platform

Each leg runs on a runner of its own architecture, so no build runs under emulation.
`docker` builds and smoke-tests Envoy.
`merge_window_docker` builds the conflict worker from the same revision with the same builder
settings. Neither pushes: each leg writes its image as an OCI archive and hands it over with its
digest, two artifacts per leg, and docker_push or merge_window_push pushes it on main. Each leg
hands its digest over as a file of its own because a matrix job output would retain only one
leg's value. The worker build, push and index jobs publish no Envoy image. A worker build failure
publishes no worker index. `release_publish` requires `merge_window_attest` to succeed, so any
failure or skip in the worker lane stops that run's `latest` move and `legion-envoy-v*` release.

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
assert. The docker job pre-pulls nothing, so unlike envoy-smoke it also pulls NATS
(testnats.HubImage), unretried. envoy-smoke has measured 1.82 s, 3.16 s and 1.88 s, and a loaded
devbox 2.2–20.7 s across four runs; the bound is deliberate headroom over those plus that pull, not
a build budget.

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
`envoy-image-digest-<arch>` and `merge-window-image-digest-<arch>`, and the archives as
`envoy-image-oci-<arch>` and `merge-window-image-oci-<arch>`. The repository's default retention
applies to all of them, so a re-run of a failed push job, of an index job or of one failed leg
still finds both legs'
artifacts (docs/solutions/github/an-artifact-a-later-job-reads-keeps-the-default-retention-so-a-re-run-of-failed-jobs-still-finds-it-pr2297.md);
the digest files are empty.

## What image_index does, and why it checks each digest

The two index jobs use the same steps, each with its own image name and artifact prefix.
Each joins its native manifests into a commit-tagged index and passes the index's digest to its
attestation job. `release_publish` reads only the Envoy index's digest, and requires both `attest`
and `merge_window_attest` to succeed.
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

and adds `--source-digest <the commit its tag names>` to pin the commit as well; the worker image
verifies the same way at `ghcr.io/cybermonklabs/legion/envoy-merge-window`. The certificate
names the workflow whose job signed, so the attestation jobs stay in this file: moved into a called
workflow, they would name that file and every consumer's check would refuse them. The subject is
the image index's digest, the one image_index, or merge_window_index for the worker's image, writes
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
whose 10-minute limit it would share: release_build took 2 min 6 s, 2 min 23 s and 6 min 56 s in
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
pushes its `envoy:<sha>` image once the run has ended green. release_publish requires attest and
merge_window_attest to succeed. The release's own Envoy and merge-window indexes therefore have
GitHub build-provenance attestations before its `legion-envoy-v*` tag and release are published.
A failure or skip in either chain skips release_publish, so that run moves no `latest` tag and
publishes no release. Any index already pushed stays in the registry. A rerun of failed jobs or a
later run on main can release the commit. Once both attestations succeed, `latest` moves whatever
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
were then. Inside it, with the tags "Determine latest" fetched, the same computation must give the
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

The Fill the cache of the earlier Dispatch builds with this release step, which main's #5182 added,
starts one of the two runs release_publish starts by workflow_dispatch; Confirm the version starts
the other, through release-push.sh restart
(#how-confirm-the-version-decides-and-what-a-lost-race-does). The release just tagged is the
previous build every pull request and merge group from now on resolves for ci.yaml's
dispatch-two-builds job, and that job only restores it: the fill of this push in
.github/workflows/ci-caches.yaml ran before the tag existed and built the release before. So the
step asks ci-caches.yaml on main to fill the Dispatch builds alone (`only: dispatch-builds`). A
workflow_dispatch made with release_publish's GITHUB_TOKEN creates a run, and actions: write lets
the token make it. Plain gh, as release_publish runs no script but release-push.sh
(check-release-credentials.sh rule 1). A refused dispatch costs builds, not the release, so it warns
The dispatch is a write, as release-push.sh restart's `gh workflow run` is, and neither is a
fetch, so the step adds one call of seconds and no retried step to `release_publish`, which keeps
`main`'s 10-minute limit (#the-jobs-budgets).

## Why release_publish dispatches the two-build job at the tag it pushed

The deployment repository moves Dispatch from the release its server runs to the next one only
on a proof that the two builds serve one database and one message bus side by side: a ci.yaml run
at the new release's commit whose dispatch-two-builds job passed with the earlier release as its
previous build. The merge group's run seldom is that proof: its job runs only when Bazel reached
one of its targets from the group's change, and it pairs the change with the newest release at
the group's base, which can be older than the release before. So once the release is published,
the step reads the release before it, the newest
legion-envoy-v* tag in the history of this commit that does not name this commit, and runs `gh
workflow run ci.yaml --ref <the tag it pushed> -f two-builds-previous=<that release's commit>`. The
run is at the release's own commit, the job runs whole, and nothing else of
ci.yaml runs but the jobs every dispatch runs. A workflow_dispatch made with release_publish's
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
